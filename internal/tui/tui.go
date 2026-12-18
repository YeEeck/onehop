// Package tui is onehop's full-screen node picker.
//
// It renders a flat list of nodes and drives a core.Session. Every operation
// that could block — starting, switching, stopping — runs in a tea.Cmd so the
// list stays responsive.
package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"onehop/internal/core"
	"onehop/internal/subscription"
)

// Session is the slice of core.Session the UI needs. Depending on an
// interface keeps the UI testable without spawning an engine.
type Session interface {
	Nodes() []subscription.Node
	Selected() string
	Running() bool
	State() core.State
	Start(ctx context.Context, node string) error
	Switch(node string) error
	Stop(ctx context.Context) error
	Restart(ctx context.Context, node string) error
	// MeasureMany starts a measurement batch and hands back the results as they
	// become final. It returns at once; the caller streams from the channel.
	MeasureMany(ctx context.Context, names []string) <-chan core.Measurement
	// WatchTraffic starts observing the running core's 实时流量 and hands back
	// its states as they change. It returns at once; cancelling ctx stops the
	// observation.
	WatchTraffic(ctx context.Context) <-chan core.TrafficUpdate
}

// Options is everything the UI needs to draw itself and drive the session.
type Options struct {
	Session    Session
	ConfigPath string
	Listen     string
	Port       int
	CoreName   string
	AllowLAN   bool
	KeepOnExit bool
	Warnings   []string
}

// Outcome reports what was left running when the UI closed.
type Outcome struct {
	Running bool
	Kept    bool
	State   core.State
}

const (
	// stopTimeout bounds shutdown when the user quits.
	stopTimeout = 8 * time.Second
	// crashPollInterval is how often the UI checks whether the core died.
	crashPollInterval = 2 * time.Second
)

var (
	titleStyle  = lipgloss.NewStyle().Bold(true)
	dimStyle    = lipgloss.NewStyle().Faint(true)
	cursorStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212"))
	activeStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	// goodStyle is activeStyle's green without the bold: a whole column of bold
	// numbers would shout louder than the node names.
	goodStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	warnStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	errStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
	statusStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	searchBox   = lipgloss.NewStyle().Foreground(lipgloss.Color("39"))
)

const (
	// measuringMark is what a column shows while its measurement is in flight.
	measuringMark = "…"
	// unmeasuredMark is what a column shows when it has no number at all. 未测,
	// 不适用 and 需要内核 share it in the list: none of them is a failure, and a
	// cell has no room to tell them apart — the status line spells them out.
	unmeasuredMark = "—"
	// reservedRows is every row the screen spends before the list window gets
	// one: the header (3), the 实时流量 slot (1), the column header (1), the
	// bottom slot that carries the scroll indicator (1), the status line (1) and
	// the help line (1). The search box is not one of them — it is drawn in the
	// status line — and the frame may never be taller than the terminal: Bubble
	// Tea drops the lines that do not fit from the top, which would take the
	// title with them.
	reservedRows = 8
	// statusIndent is the two cells in front of the status line.
	statusIndent = "  "
	// readingsSeparator sits between the two readings in the status line.
	readingsSeparator = " · "
)

const (
	// handshakeWidth is the fixed width of the 握手 column. Six cells hold the
	// longest reading a probe can produce: "3000ms".
	handshakeWidth = 6
	// handshakeFast is the exclusive upper bound of the green band.
	handshakeFast = 50 * time.Millisecond
	// handshakeSlow is the exclusive upper bound of the yellow band; anything
	// slower is red.
	handshakeSlow = 150 * time.Millisecond

	// relayWidth is the fixed width of the 经节点 column. Seven cells hold the
	// longest reading the core can report: "65535ms", the ceiling of the 16-bit
	// millisecond value the delay endpoint returns.
	relayWidth = 7
	// relayFast is the exclusive upper bound of the 经节点 green band.
	relayFast = 100 * time.Millisecond
	// relaySlow is the exclusive upper bound of the 经节点 yellow band; anything
	// slower is red.
	relaySlow = 300 * time.Millisecond
)

const (
	// twoColumnWidth is the narrowest terminal that shows both numeric columns.
	// Below it the 握手 column is dropped and its cells go to the node names: the
	// 经节点 number is the one that decides the choice, and a name squeezed to a
	// few characters decides nothing.
	twoColumnWidth = 100
	// minNameWidth is the floor the node name keeps when the type, the address
	// and the numeric columns have taken their share. The name is the only part
	// of a row that says which node the row is about, so it is never squeezed
	// past this to make room for a number.
	minNameWidth = 10
	// maxTypeWidth bounds the type column; every type onehop knows is shorter,
	// and a longer one is cut with an ellipsis.
	maxTypeWidth = 12
)

// Run starts the TUI and blocks until the user quits.
func Run(opts Options) (Outcome, error) {
	if opts.Session == nil {
		return Outcome{}, fmt.Errorf("session 为空")
	}
	root := newModel(opts)

	program := tea.NewProgram(root, tea.WithAltScreen())
	final, err := program.Run()
	if err != nil {
		return Outcome{}, err
	}

	result, ok := final.(*model)
	if !ok {
		return Outcome{}, fmt.Errorf("TUI 状态异常")
	}
	return Outcome{
		Running: result.session.Running(),
		Kept:    result.keep,
		State:   result.session.State(),
	}, nil
}

// newModel builds the initial state with no filter applied.
func newModel(opts Options) *model {
	m := &model{
		session:          opts.Session,
		nodes:            opts.Session.Nodes(),
		config:           opts.ConfigPath,
		listen:           opts.Listen,
		port:             opts.Port,
		coreName:         opts.CoreName,
		allowLAN:         opts.AllowLAN,
		keep:             opts.KeepOnExit,
		warnings:         opts.Warnings,
		width:            80,
		height:           24,
		state:            opts.Session.State(),
		measurements:     make(map[string]core.Measurement),
		measuring:        make(map[string]bool),
		invalidatedRelay: make(map[string]bool),
	}
	m.applyFilter()
	if len(opts.Warnings) > 0 {
		m.status = fmt.Sprintf("已解析 %d 个节点，%d 条警告", len(m.nodes), len(opts.Warnings))
	} else {
		m.status = fmt.Sprintf("已解析 %d 个节点，按 Enter 启动", len(m.nodes))
	}
	return m
}

// model is the Bubble Tea state machine.
type model struct {
	session Session
	nodes   []subscription.Node
	visible []int
	cursor  int

	// top is the first row the list draws. It is state, not a number derived
	// from the cursor: the cursor walks inside the window, and the window follows
	// only when the cursor would leave it. Deriving the window from the cursor
	// instead pins the cursor to the bottom edge, so ↓ looks like the arrow
	// travels while ↑ scrolls the list straight away.
	top int

	query     string
	searching bool

	width, height int
	status        string
	failing       bool
	busy          bool
	quitting      bool

	// measurements and measuring are keyed by node name, never by row
	// position: the list can be filtered, and the index column prints the
	// subscription index rather than the row the node happens to sit on.
	measurements map[string]core.Measurement
	measuring    map[string]bool
	// invalidatedRelay marks the nodes whose 经节点 number was produced by a core
	// that has since stopped. The number stays on screen, dimmed: it is a fact
	// about the core that measured it, not about the core that runs now.
	invalidatedRelay map[string]bool
	// batch is the measurement batch in flight, or nil. batchID numbers the
	// batches so a cancelled one cannot write over the batch that replaced it.
	batch   *batch
	batchID int

	// order is how the rows are arranged. It is not re-applied when a result
	// arrives: the rows are rebuilt when the user presses o and when a batch
	// ends, so the list cannot reshuffle itself under an in-flight … marker.
	order sortOrder

	// traffic is the latest 实时流量 reading for the running core, or nil when
	// there is none. trafficObs is the observation producing it; its id keeps a
	// cancelled observation's late update off the next core's reading.
	traffic    *core.TrafficUpdate
	trafficObs *trafficObs
	trafficID  int

	state    core.State
	config   string
	listen   string
	port     int
	coreName string
	allowLAN bool
	keep     bool
	warnings []string
}

func (m *model) Init() tea.Cmd {
	return tea.Tick(crashPollInterval, func(t time.Time) tea.Msg { return pollMsg{} })
}

// pollMsg asks the UI to re-read session state so a dead core becomes visible.
type pollMsg struct{}

type startedMsg struct {
	node string
	err  error
}

type switchedMsg struct {
	node string
	err  error
}

type stoppedMsg struct{ err error }

type restartedMsg struct {
	node string
	err  error
}

// measuredMsg carries one node's fresh measurement back to the UI. batchID ties
// it to the batch that produced it: a cancelled batch's last results must not
// write over the batch that replaced it.
type measuredMsg struct {
	batchID int
	result  core.Measurement
}

// measureDoneMsg means a batch's channel is closed, so every node it was going
// to measure has had its answer (or the batch was cancelled and stopped).
type measureDoneMsg struct{ batchID int }

// batchPhase is the point in a batch's life the status line is wording.
type batchPhase int

const (
	batchStarted batchPhase = iota
	batchRunning
	batchFinished
	batchCancelled
)

// batch is one measurement batch: the results still to come, the cancel that
// stops it, and the bookkeeping the status line shows.
type batch struct {
	batchID int
	// node is the single node this batch measures, or "" for a sweep. It is what
	// the message below branches on, and the batch of one is the only thing the
	// status line treats differently from a sweep.
	node    string
	done    int
	total   int
	results <-chan core.Measurement
	cancel  context.CancelFunc
}

// message is what the status line says about the batch at phase.
//
// A batch of one is not a sweep: nobody asked for a counter that reads 0/1, and
// the node name is the whole question, so a single measurement says which node it
// is measuring and then that it is done. This method is the one place that
// distinction is allowed to show; everything else in the model treats a batch as
// a batch.
func (b *batch) message(phase batchPhase) string {
	if b.node != "" {
		switch phase {
		case batchStarted, batchRunning:
			// Still the same one node: the counter would only say 0/1 or 1/1.
			return "正在测延迟 → " + b.node
		case batchFinished:
			return "已测完 " + b.node
		}
		// A cancelled single measurement reports how far it got like any other
		// batch: stopping has nothing node-specific to say.
	}
	switch phase {
	case batchStarted, batchRunning:
		return fmt.Sprintf("正在测试 %d/%d", b.done, b.total)
	case batchFinished:
		return fmt.Sprintf("测试完成 %d/%d", b.done, b.total)
	default:
		return fmt.Sprintf("已取消测试（已测 %d/%d）", b.done, b.total)
	}
}

type quitMsg struct{ err error }

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		// A shorter terminal can cut the cursor out of the window; the window
		// gives way, never the cursor.
		m.scrollIntoView()
		return m, nil

	case pollMsg:
		m.state = m.session.State()
		return m, tea.Tick(crashPollInterval, func(t time.Time) tea.Msg { return pollMsg{} })

	case trafficMsg:
		if m.trafficObs == nil || msg.id != m.trafficObs.id {
			return m, nil
		}
		update := msg.update
		m.traffic = &update
		return m, nextTrafficCmd(m.trafficObs)

	case trafficDoneMsg:
		if m.trafficObs == nil || msg.id != m.trafficObs.id {
			return m, nil
		}
		// The stream is over, but its last state is still the reading on
		// screen: 不支持, 不可用 and 采样中断 stay visible until the core goes.
		m.trafficObs.cancel()
		m.trafficObs = nil
		return m, nil

	case startedMsg:
		m.busy = false
		m.state = m.session.State()
		return m, m.finishCoreStart(msg.err, "", fmt.Sprintf("已启动: %s（%s）", msg.node, m.state.ProxyAddr))

	case switchedMsg:
		m.busy = false
		m.state = m.session.State()
		if msg.err != nil {
			m.fail(msg.err.Error())
		} else {
			m.failing = false
			m.status = fmt.Sprintf("已切换到: %s", msg.node)
		}
		return m, nil

	case stoppedMsg:
		m.busy = false
		m.state = m.session.State()
		// The reading belonged to the core that is gone; it goes with it.
		m.stopTraffic()
		// The core every 经节点 number came from is gone: stop asking it, and keep
		// what it already said only as a memory that no longer holds.
		m.cancelMeasure()
		invalidated := m.markRelayInvalidated()
		if msg.err != nil {
			m.fail(msg.err.Error())
			return m, nil
		}
		m.failing = false
		if invalidated > 0 {
			m.status = "已停止 · 经节点结果已失效"
		} else {
			m.status = "已停止"
		}
		return m, nil

	case restartedMsg:
		m.busy = false
		m.state = m.session.State()
		// A restart replaces the core, so a batch aimed at the old one is
		// measuring something that no longer exists.
		m.cancelMeasure()
		return m, m.finishCoreStart(msg.err, "重启失败", fmt.Sprintf("已重启: %s", msg.node))

	case measuredMsg:
		return m.handleMeasured(msg)

	case measureDoneMsg:
		return m.handleMeasureDone(msg)

	case quitMsg:
		if msg.err != nil {
			m.fail(msg.err.Error())
			m.quitting = false
			return m, nil
		}
		return m, tea.Quit

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m *model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.searching {
		return m.handleSearchKey(msg)
	}

	// Ctrl+C always works, even mid-operation.
	if msg.String() == "ctrl+c" {
		return m.quit()
	}
	if m.quitting {
		return m, nil
	}

	switch msg.String() {
	case "q":
		return m.quit()
	case "/":
		m.searching = true
		m.query = ""
		m.applyFilter()
		return m, nil
	case "up", "k":
		m.move(-1)
		return m, nil
	case "down", "j":
		m.move(1)
		return m, nil
	case "pgup":
		m.movePage(-1)
		return m, nil
	case "pgdown":
		m.movePage(1)
		return m, nil
	case "home", "g":
		m.cursorClamp(0)
		return m, nil
	case "end", "G":
		m.cursorClamp(len(m.visible) - 1)
		return m, nil
	case "enter":
		return m.activate()
	case "s":
		return m.toggle()
	case "r":
		return m.restart()
	case "t":
		return m.measureCursor()
	case "T":
		return m.measureVisible()
	case "o":
		return m.toggleOrder()
	case "esc":
		// Esc only means "stop measuring" when nothing else claims it: while
		// searching it belongs to the search box, and with no batch running it is
		// still the no-op it has always been.
		return m.cancelBatch()
	}
	return m, nil
}

func (m *model) handleSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.searching = false
		m.query = ""
		m.applyFilter()
		m.status = "已清除搜索"
		return m, nil
	case "enter":
		m.searching = false
		if len(m.visible) == 0 {
			m.status = "没有匹配的节点"
			return m, nil
		}
		m.status = fmt.Sprintf("匹配 %d 个节点，按 Enter 启动或切换", len(m.visible))
		return m, nil
	case "backspace":
		if m.query != "" {
			m.query = m.query[:len(m.query)-1]
			m.applyFilter()
		}
		return m, nil
	case "ctrl+c":
		return m.quit()
	case "up":
		m.move(-1)
		return m, nil
	case "down":
		m.move(1)
		return m, nil
	case "pgup":
		m.movePage(-1)
		return m, nil
	case "pgdown":
		m.movePage(1)
		return m, nil
	default:
		if len(msg.Runes) > 0 {
			m.query += string(msg.Runes)
			m.applyFilter()
		}
		return m, nil
	}
}

// activate starts the core on the highlighted node, or switches to it.
func (m *model) activate() (tea.Model, tea.Cmd) {
	if m.busy || m.quitting {
		return m, nil
	}
	node, ok := m.current()
	if !ok {
		m.status = "没有可选的节点"
		return m, nil
	}

	if m.session.Running() {
		if m.serverNode() == node.Name {
			m.status = fmt.Sprintf("%s 已经在运行", node.Name)
			return m, nil
		}
		m.busy = true
		m.status = "正在切换 → " + node.Name
		return m, m.switchCmd(node.Name)
	}

	m.busy = true
	m.status = "正在启动 → " + node.Name
	return m, m.startCmd(node.Name)
}

// toggle stops the core, or starts it on the highlighted node.
func (m *model) toggle() (tea.Model, tea.Cmd) {
	if m.busy || m.quitting {
		return m, nil
	}
	if m.session.Running() {
		m.busy = true
		m.status = "正在停止…"
		// The reading belongs to the core being stopped: it goes as soon as the
		// stop begins, not when the stop answers. A failed stop leaves no core
		// behind either, so the old reading must not come back later.
		m.stopTraffic()
		return m, m.stopCmd()
	}
	node, ok := m.current()
	if !ok {
		m.status = "没有可选的节点"
		return m, nil
	}
	m.busy = true
	m.status = "正在启动 → " + node.Name
	return m, m.startCmd(node.Name)
}

// restart tears the core down and brings it back on the highlighted node.
func (m *model) restart() (tea.Model, tea.Cmd) {
	if m.busy || m.quitting {
		return m, nil
	}
	node := m.serverNode()
	if node == "" {
		if current, ok := m.current(); ok {
			node = current.Name
		}
	}
	if node == "" {
		m.status = "没有可重启的节点"
		return m, nil
	}
	m.busy = true
	m.status = "正在重启 → " + node
	// A restart replaces the core, so the old reading goes as soon as the
	// restart begins and cannot come back if it fails.
	m.stopTraffic()
	return m, m.restartCmd(node)
}

// measureCursor measures the highlighted node: its handshake, and — when a core
// is running — its 经节点延迟.
func (m *model) measureCursor() (tea.Model, tea.Cmd) {
	if m.quitting {
		return m, nil
	}
	node, ok := m.current()
	if !ok {
		m.status = "没有可测的节点"
		return m, nil
	}
	return m, m.beginMeasure([]string{node.Name})
}

// measureVisible measures every node the current search shows — the visible
// set, not the whole subscription, so a filter is also a way to sweep less.
func (m *model) measureVisible() (tea.Model, tea.Cmd) {
	if m.quitting {
		return m, nil
	}
	names := make([]string, 0, len(m.visible))
	for _, index := range m.visible {
		names = append(names, m.nodes[index].Name)
	}
	if len(names) == 0 {
		m.status = "没有可测的节点"
		return m, nil
	}
	return m, m.beginMeasure(names)
}

// beginMeasure starts a batch, replacing whatever was measuring.
//
// It never sets busy: the batch runs behind a channel, so moving the cursor,
// searching, switching and stopping all keep working while it is in flight. It
// also never touches the core's lifecycle: a stopped core stays stopped, and the
// relay half then comes back as "needs a core" rather than as a failure.
//
// Pressing a measure key while something is measuring cancels and restarts, not
// because the user is impatient but because a second press means "again": two
// batches over the same nodes would only race each other.
func (m *model) beginMeasure(names []string) tea.Cmd {
	m.cancelMeasure()
	m.batchID++

	ctx, cancel := context.WithCancel(context.Background())
	m.measuring = make(map[string]bool, len(names))
	for _, name := range names {
		m.measuring[name] = true
	}
	m.batch = &batch{
		batchID: m.batchID,
		node:    singleNode(names),
		total:   len(names),
		results: m.session.MeasureMany(ctx, names),
		cancel:  cancel,
	}

	m.failing = false
	m.status = m.batch.message(batchStarted)
	return m.nextResultCmd()
}

// singleNode is the name a batch measures on its own, or "" when it is a sweep.
func singleNode(names []string) string {
	if len(names) == 1 {
		return names[0]
	}
	return ""
}

// nextResultCmd reads one result out of the batch. A Bubble Tea command returns
// exactly one message, so the update loop arms this again after every result and
// the channel's close becomes measureDoneMsg.
func (m *model) nextResultCmd() tea.Cmd {
	running := m.batch
	return func() tea.Msg {
		result, ok := <-running.results
		if !ok {
			return measureDoneMsg{batchID: running.batchID}
		}
		return measuredMsg{batchID: running.batchID, result: result}
	}
}

// handleMeasured files one arriving result. A result from a batch that was
// cancelled or replaced is dropped: the newer batch is the one the user is
// watching, and its numbers must not be overwritten by the older batch's stragglers.
func (m *model) handleMeasured(msg measuredMsg) (tea.Model, tea.Cmd) {
	if m.batch == nil || msg.batchID != m.batch.batchID {
		return m, nil
	}
	delete(m.measuring, msg.result.Node)
	delete(m.invalidatedRelay, msg.result.Node)
	m.measurements[msg.result.Node] = msg.result
	m.batch.done++

	// The reading itself is drawn from m.measurements, so the message only has to
	// keep the progress honest.
	m.status = m.batch.message(batchRunning)
	return m, m.nextResultCmd()
}

// handleMeasureDone closes out a batch whose channel is finished.
func (m *model) handleMeasureDone(msg measureDoneMsg) (tea.Model, tea.Cmd) {
	if m.batch == nil || msg.batchID != m.batch.batchID {
		return m, nil
	}
	finished := m.batch.message(batchFinished)
	m.cancelMeasure()
	m.failing = false
	m.status = finished
	return m, nil
}

// cancelBatch stops a running batch and says how far it got.
func (m *model) cancelBatch() (tea.Model, tea.Cmd) {
	if m.batch == nil {
		return m, nil
	}
	cancelled := m.batch.message(batchCancelled)
	m.cancelMeasure()
	m.failing = false
	m.status = cancelled
	return m, nil
}

// cancelMeasure stops the batch in flight, if any, and forgets it. Whatever it
// already reported stays on screen: the numbers were real when they were taken.
//
// A batch ending — finished or cancelled — is also the one moment besides o when
// the rows are allowed to move: the numbers it produced are final, so the order
// is rebuilt once, here, instead of between two results.
func (m *model) cancelMeasure() {
	if m.batch == nil {
		return
	}
	m.batch.cancel()
	m.batch = nil
	m.measuring = make(map[string]bool)
	m.applyFilter()
}

// finishCoreStart settles what a start or restart result means for the parts
// of the screen that belong to the core. A failure drops the old 实时流量
// reading and shows the error; a success clears the previous core's 经节点
// results (the handshake numbers stay, because they never involved a core),
// forgets the error, announces the new core and begins observing its 实时流量.
// failureLabel names the operation in the error line when it needs one.
func (m *model) finishCoreStart(err error, failureLabel, successStatus string) tea.Cmd {
	if err != nil {
		m.stopTraffic()
		if failureLabel == "" {
			m.fail(err.Error())
		} else {
			m.fail(failureLabel + ": " + err.Error())
		}
		return nil
	}
	m.clearRelay()
	m.failing = false
	m.status = successStatus
	// A new core starts its 实时流量 from zero; startTraffic clears the old
	// reading before the new observation sends its first state.
	return m.startTraffic()
}

// clearRelay forgets every 经节点 result, keeping the handshake numbers: a core
// that has just (re)started has measured nothing through any node, and a number
// from the previous core would be read as this one's.
func (m *model) clearRelay() {
	for name, result := range m.measurements {
		result.Relay = core.RelayResult{}
		m.measurements[name] = result
	}
	m.invalidatedRelay = make(map[string]bool)
}

// markRelayInvalidated flags the 经节点 results that the core which just stopped
// produced, and reports how many it flagged.
func (m *model) markRelayInvalidated() int {
	invalidated := 0
	for name, result := range m.measurements {
		switch result.Relay.Verdict {
		case core.VerdictMeasured, core.VerdictFailed:
			m.invalidatedRelay[name] = true
			invalidated++
		}
	}
	return invalidated
}

// reading is one column's verdict, rendered once for the two places it is shown.
//
// A cell has room for one number or one mark; the status line has room for the
// words. Both come out of one switch per column, so the cell and the reading
// segment at the bottom of the screen cannot disagree about what a verdict means.
type reading struct {
	// cell is the few characters the column itself holds.
	cell string
	// segment is what the status line says, label included: the label belongs to
	// the reading because a failed relay says "经节点失败: 超时", not
	// "经节点 失败: 超时".
	segment string
	// style draws both.
	style lipgloss.Style
}

// relayReading maps a 经节点延迟 result onto the cell the column draws and the
// words the status line uses for it.
//
// The reasons for having no number are spelled out differently on purpose: a
// stopped core is something the user can fix, an unsupported backend is not, and
// neither is a failure of the node.
//
// 失效 wins over everything: a number produced by a core that has stopped keeps
// its digits but loses its colour and its alarm, because it no longer describes
// the core that runs now.
func relayReading(invalidated bool, result core.RelayResult) reading {
	var out reading
	switch result.Verdict {
	case core.VerdictMeasured:
		number := formatLatency(result.Latency)
		out = reading{cell: number, segment: "经节点 " + number, style: bandStyle(relayBand(result.Latency))}
	case core.VerdictFailed:
		out = reading{cell: "✗", segment: "经节点失败", style: errStyle}
		// The core's own wording wins when it gave one: it knows why the request
		// through this node failed and the bare word 失败 would not say it.
		if result.Err != nil {
			out.segment += ": " + result.Err.Error()
		}
	case core.VerdictUnsupported:
		out = reading{cell: "不支持", segment: "经节点 不支持", style: dimStyle}
	case core.VerdictNeedsCore:
		out = reading{cell: unmeasuredMark, segment: "经节点 需要先启动内核", style: dimStyle}
	case core.VerdictNotApplicable:
		out = reading{cell: unmeasuredMark, segment: "经节点 不适用", style: dimStyle}
	default:
		out = reading{cell: unmeasuredMark, segment: "经节点 " + unmeasuredMark, style: dimStyle}
	}
	if invalidated {
		out.style = dimStyle
	}
	return out
}

// handshakeReading maps a 握手延迟 result onto the cell the column draws and the
// words the status line uses for it.
func handshakeReading(result core.HandshakeResult) reading {
	switch result.Verdict {
	case core.VerdictMeasured:
		number := formatLatency(result.Latency)
		return reading{cell: number, segment: "握手 " + number, style: bandStyle(handshakeBand(result.Latency))}
	case core.VerdictFailed:
		reason := "连接失败"
		if result.Err != nil {
			reason = result.Err.Error()
		}
		return reading{cell: "✗", segment: "握手 " + reason, style: errStyle}
	case core.VerdictNotApplicable:
		return reading{cell: unmeasuredMark, segment: "握手 不适用（UDP 传输节点）", style: dimStyle}
	default:
		return reading{cell: unmeasuredMark, segment: "握手 " + unmeasuredMark, style: dimStyle}
	}
}

func (m *model) quit() (tea.Model, tea.Cmd) {
	if m.quitting {
		return m, nil
	}
	// Nothing may outlive the screen: a batch still in flight would otherwise keep
	// talking to a core that is about to be stopped, and quitting never waits for
	// a measurement to finish. The 实时流量 observation is cancelled just as
	// eagerly; its stream does not hold up the exit.
	m.stopTraffic()
	m.cancelMeasure()
	if m.session.Running() && !m.keep {
		m.busy = true
		m.quitting = true
		m.status = "正在停止内核…"
		return m, m.stopThenQuitCmd()
	}
	return m, tea.Quit
}

func (m *model) startCmd(node string) tea.Cmd {
	session := m.session
	return func() tea.Msg {
		err := session.Start(context.Background(), node)
		return startedMsg{node: node, err: err}
	}
}

func (m *model) switchCmd(node string) tea.Cmd {
	session := m.session
	return func() tea.Msg {
		return switchedMsg{node: node, err: session.Switch(node)}
	}
}

func (m *model) stopCmd() tea.Cmd {
	session := m.session
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		return stoppedMsg{err: session.Stop(ctx)}
	}
}

func (m *model) restartCmd(node string) tea.Cmd {
	session := m.session
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout+readyGrace)
		defer cancel()
		return restartedMsg{node: node, err: session.Restart(ctx, node)}
	}
}

func (m *model) stopThenQuitCmd() tea.Cmd {
	session := m.session
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		return quitMsg{err: session.Stop(ctx)}
	}
}

// readyGrace pads the restart timeout to cover core startup.
const readyGrace = 20 * time.Second

func (m *model) fail(message string) {
	m.failing = true
	m.status = message
}

func (m *model) current() (subscription.Node, bool) {
	if m.cursor < 0 || m.cursor >= len(m.visible) {
		return subscription.Node{}, false
	}
	return m.nodes[m.visible[m.cursor]], true
}

// serverNode returns the node the session is actually bound to.
func (m *model) serverNode() string {
	if !m.session.Running() {
		return ""
	}
	return m.session.Selected()
}

func (m *model) move(delta int) {
	m.cursorClamp(m.cursor + delta)
}

// movePage moves the cursor and the window together by one screenful, so the
// cursor keeps the row it was on. Moving only the cursor would drag the window
// one row at a time under it; moving only the window would pull the rows out
// from under the cursor. At either end the window stops and the cursor stops
// with it.
func (m *model) movePage(delta int) {
	height := m.listHeight()
	total := len(m.visible)
	if total == 0 {
		return
	}
	cursor := m.cursor + delta*height
	if cursor < 0 {
		cursor = 0
	}
	if cursor >= total {
		cursor = total - 1
	}
	top := m.top + delta*height
	if last := total - height; top > last {
		top = last
	}
	if top < 0 {
		top = 0
	}
	m.cursor = cursor
	m.top = top
	m.scrollIntoView()
}

func (m *model) cursorClamp(value int) {
	if len(m.visible) == 0 {
		m.cursor = 0
		m.top = 0
		return
	}
	if value < 0 {
		value = 0
	}
	if value >= len(m.visible) {
		value = len(m.visible) - 1
	}
	m.cursor = value
	m.scrollIntoView()
}

// scrollIntoView moves the window the least it can and still show the cursor.
//
// Every path that can put the cursor somewhere else ends here — arrow keys, page
// keys, Home/End, a rebuilt list, a resized terminal — so "the window follows
// only when the cursor leaves it" holds everywhere by construction.
func (m *model) scrollIntoView() {
	m.top = windowTop(m.top, m.cursor, m.listHeight(), len(m.visible))
}

// windowTop returns the first row of the window that shows cursor, moving the
// window only when the cursor is outside it.
//
// It is pure so the rule can be checked without a model or a terminal: inside
// the window the answer is top unchanged, one row past either edge moves the
// window by exactly one row, and the result always sits inside the list. That
// symmetry is what keeps ↓ and ↑ behaving alike instead of pinning the cursor to
// one edge.
func windowTop(top, cursor, height, total int) int {
	if total <= 0 {
		return 0
	}
	if height < 1 {
		height = 1
	}
	if cursor < 0 {
		cursor = 0
	}
	if cursor >= total {
		cursor = total - 1
	}
	// The window cannot start before the first row or run past the last page.
	// This is also the answer for a list shorter than the window, and what a
	// filter that shrinks the list or a terminal that grows leaves behind.
	lastTop := total - height
	if lastTop < 0 {
		lastTop = 0
	}
	if top > lastTop {
		top = lastTop
	}
	if top < 0 {
		top = 0
	}
	if cursor < top {
		return cursor
	}
	if cursor >= top+height {
		return cursor - height + 1
	}
	return top
}

// applyFilter recomputes the visible index list from the query, arranges it in
// the current order and puts the cursor back on the node it was pointing at.
//
// Filtering and ordering are orthogonal and both live here: the query decides
// which rows exist, the order decides where they sit, and either can change
// without touching the other.
func (m *model) applyFilter() {
	// The name is the only stable identity a row has: the row list moves under
	// the cursor, and the index column prints the subscription position rather
	// than the row the node currently sits on.
	name := m.cursorName()

	m.visible = m.visible[:0]
	needle := strings.ToLower(strings.TrimSpace(m.query))
	for i, node := range m.nodes {
		if needle == "" || nodeMatches(node, needle) {
			m.visible = append(m.visible, i)
		}
	}
	m.visible = orderIndices(m.nodes, m.visible, m.order, m.measurements)
	m.focus(name)
}

// cursorName is the node the cursor points at, by name.
func (m *model) cursorName() string {
	node, ok := m.current()
	if !ok {
		return ""
	}
	return node.Name
}

// focus puts the cursor back on name when it is still visible, and clamps the
// position otherwise. A reorder never loses the node the user was looking at; a
// filter can hide it, and then the nearest row is the best that can be done.
func (m *model) focus(name string) {
	if name != "" {
		for position, index := range m.visible {
			if m.nodes[index].Name == name {
				m.cursor = position
				m.scrollIntoView()
				return
			}
		}
	}
	m.cursorClamp(m.cursor)
}

func nodeMatches(node subscription.Node, needle string) bool {
	if strings.Contains(strings.ToLower(node.Name), needle) {
		return true
	}
	// The list draws the name through displayText (🇭🇰 becomes HK), so a search
	// for what the user sees has to match too.
	if strings.Contains(strings.ToLower(displayText(node.Name)), needle) {
		return true
	}
	if strings.Contains(strings.ToLower(node.Type), needle) {
		return true
	}
	return strings.Contains(strings.ToLower(node.Server), needle)
}

func (m *model) listHeight() int {
	// The column header takes one of the rows the list can use, and the 经节点
	// column is drawn at every width, so that row is always spent.
	height := m.height - reservedRows
	if height < 3 {
		height = 3
	}
	return height
}

func (m *model) View() string {
	if m.quitting && m.busy {
		return m.renderFarewell()
	}

	// Every part is one line except the header (three) and the list (its column
	// header plus the window), and none of them ends with a newline: joining the
	// parts is the whole frame, and its height is what reservedRows promises.
	return strings.Join([]string{
		m.renderHeader(),
		// The 实时流量 line takes over the blank row between the header and the
		// list; when there is no reading it stays that blank row.
		m.renderTraffic(),
		m.renderList(),
		m.renderScrollSlot(),
		m.renderStatus(),
		m.renderHelp(),
	}, "\n")
}

func (m *model) renderHeader() string {
	state := m.state
	title := titleStyle.Render("onehop")
	badge := dimStyle.Render(m.coreName)

	mode := listenLabel(m.listen, m.port, m.allowLAN)
	left := fmt.Sprintf("%s %s  ·  %d 个节点", title, badge, len(m.nodes))
	right := fmt.Sprintf("监听 %s", mode)
	line := spread(left, right, m.width)

	// The config name and the core line are the node's own text and can be longer
	// than the terminal: they are cut here so no header row can ever spill past the
	// frame's width.
	second := dimStyle.Render(filepathBase(m.config))
	if state.Running {
		third := activeStyle.Render("● " + displayText(state.Node) + "  " + state.ProxyAddr)
		return line + "\n" + truncatePlain(second, m.width) + "\n" + truncatePlain(third, m.width)
	}
	return line + "\n" + truncatePlain(second, m.width) + "\n" + dimStyle.Render("○ 未启动")
}

// renderList draws the window of visible nodes under its column header.
func (m *model) renderList() string {
	if len(m.visible) == 0 {
		return dimStyle.Render("  （没有匹配的节点）")
	}

	height := m.listHeight()
	// The window is state, not a function of the cursor. The same rule is asked
	// here only so a top that has not caught up yet can never draw a window the
	// cursor is not in.
	start := windowTop(m.top, m.cursor, height, len(m.visible))
	end := start + height
	if end > len(m.visible) {
		end = len(m.visible)
	}

	activeName := ""
	if m.state.Running {
		activeName = m.state.Node
	}
	indexWidth := len(fmt.Sprintf("%d", len(m.nodes)))

	lines := make([]string, 0, 1+end-start)
	lines = append(lines, m.renderColumnHeader())
	for position := start; position < end; position++ {
		node := m.nodes[m.visible[position]]
		lines = append(lines, m.renderRow(node, m.visible[position], indexWidth, position == m.cursor, node.Name == activeName))
	}
	return strings.Join(lines, "\n")
}

// renderScrollSlot draws the one row between the window and the status line: the
// scroll indicator while the list is longer than the window, and the blank
// separator that has always sat there otherwise. It is a row of its own rather
// than a tail on the list so the window keeps a fixed height and the frame can be
// counted exactly.
func (m *model) renderScrollSlot() string {
	if len(m.visible) <= m.listHeight() {
		return ""
	}
	return dimStyle.Render(fmt.Sprintf("  … %d/%d", m.cursor+1, len(m.visible)))
}

func (m *model) renderRow(node subscription.Node, sourceIndex, indexWidth int, isCursor, isActive bool) string {
	// Gutter: a cursor arrow, then a dot for the node the core is bound to.
	gutter := "  "
	if isCursor {
		gutter = cursorStyle.Render("▸ ")
	}
	mark := "  "
	if isActive {
		mark = activeStyle.Render("● ")
	}
	index := dimStyle.Render(fmt.Sprintf("%*d", indexWidth, sourceIndex+1))

	// Type and address get bounded columns; the name absorbs the remainder. The
	// name is drawn through displayText: only glyphs every terminal counts the
	// same way reach the fixed columns.
	address := node.Address()
	name := displayText(node.Name)
	plan := planRow(m.width, indexWidth, ansi.StringWidth(node.Type), ansi.StringWidth(address), m.showsHandshakeColumn())

	row := gutter + mark + index + " " + padRight(truncateText(name, plan.nameWidth), plan.nameWidth)
	if plan.typeWidth > 0 {
		row += " " + dimStyle.Render(padRight(truncateText(node.Type, plan.typeWidth), plan.typeWidth))
	}
	if plan.addrWidth > 0 {
		row += " " + padLeft(truncateText(address, plan.addrWidth), plan.addrWidth)
	}
	row += m.renderNumbers(node)

	// A terminal this narrow cannot hold even the fixed columns. Cut the row here,
	// with the same function the renderer would use, so the layout's promise (no
	// row is ever wider than the terminal) holds in one place instead of depending
	// on who measures first.
	if ansi.StringWidth(row) > m.width {
		row = ansi.Truncate(row, m.width, "")
	}
	return row
}

// rowPlan is how one list row spends the terminal's width. The row and the width
// budget both ask it, so a column cannot be counted twice or forgotten the way
// the four separators once were.
type rowPlan struct {
	indexWidth int
	nameWidth  int
	// typeWidth and addrWidth are 0 when that column is dropped so the name stays
	// readable on a narrow terminal.
	typeWidth int
	addrWidth int
	handshake bool
}

// planRow lays out one row at width.
//
// Type and address take their own caps first. When that leaves the name less than
// minNameWidth the address gives way, and then the type: the name is the only part
// of a row that says which node the row is about, while the numbers are the reason
// the list exists, so a column of addresses is worth less than a readable name.
// The name then takes whatever is left, one cell at least.
func planRow(width, indexWidth, wantType, wantAddr int, handshake bool) rowPlan {
	plan := rowPlan{indexWidth: indexWidth, handshake: handshake}
	plan.typeWidth = wantType
	if plan.typeWidth > maxTypeWidth {
		plan.typeWidth = maxTypeWidth
	}
	plan.addrWidth = wantAddr
	if limit := width / 3; plan.addrWidth > limit {
		plan.addrWidth = limit
	}

	for plan.addrWidth > 0 && width-plan.fixedCells() < minNameWidth {
		plan.addrWidth = 0
	}
	for plan.typeWidth > 0 && width-plan.fixedCells() < minNameWidth {
		plan.typeWidth = 0
	}
	plan.nameWidth = width - plan.fixedCells()
	if plan.nameWidth < 1 {
		plan.nameWidth = 1
	}
	return plan
}

// fixedCells is every cell of a row except the name: the gutter and the active
// mark (two cells each), the index, one separator per shown column, and the
// numeric block — whose own leading separator numericWidth already counts.
func (p rowPlan) fixedCells() int {
	cells := 2 + 2 + p.indexWidth + 1 + numericWidth(p.handshake)
	if p.typeWidth > 0 {
		cells += 1 + p.typeWidth
	}
	if p.addrWidth > 0 {
		cells += 1 + p.addrWidth
	}
	return cells
}

// cells is how wide the whole row comes out: the invariant the layout is built on,
// since a row wider than the terminal is a row the renderer cuts at the right end,
// where the 经节点 number sits.
func (p rowPlan) cells() int {
	return p.fixedCells() + p.nameWidth
}

// renderNumbers draws the numeric columns that are currently shown, one leading
// separator each, so the row and the column header stay in step whichever
// columns survive the terminal width.
func (m *model) renderNumbers(node subscription.Node) string {
	var builder strings.Builder
	if m.showsHandshakeColumn() {
		builder.WriteString(" ")
		builder.WriteString(m.renderHandshakeCell(node))
	}
	// The 经节点 column is drawn at every width: a list that shows no number at
	// all says nothing about which node to pick, which is why the numbers exist.
	builder.WriteString(" ")
	builder.WriteString(m.renderRelayCell(node))
	return builder.String()
}

// numericWidth is the display width renderNumbers needs, separators included.
func numericWidth(handshake bool) int {
	width := 1 + relayWidth
	if handshake {
		width += 1 + handshakeWidth
	}
	return width
}

// renderHandshakeCell draws the 握手 column for one node.
func (m *model) renderHandshakeCell(node subscription.Node) string {
	if m.measuring[node.Name] {
		return dimStyle.Render(padLeft(measuringMark, handshakeWidth))
	}
	reading := handshakeReading(m.measurements[node.Name].Handshake)
	return reading.style.Render(padLeft(reading.cell, handshakeWidth))
}

// renderColumnHeader labels the numeric columns above the rows. Each label is
// right-aligned inside its own column, so it sits over the cells it names.
func (m *model) renderColumnHeader() string {
	cells := make([]string, 0, 2)
	if m.showsHandshakeColumn() {
		cells = append(cells, padLeft("握手", handshakeWidth))
	}
	cells = append(cells, padLeft("经节点", relayWidth))
	return dimStyle.Render(padLeft(strings.Join(cells, " "), m.width))
}

// showsHandshakeColumn reports whether the 握手 column is rendered.
//
// It is the column the narrow layout gives up: the 经节点 number is the one that
// decides between two nodes, and on a small terminal seven more cells of node
// name are worth more than a second number. This method is the whole layout
// seam — the row, the column header and the width budget all ask it instead of
// measuring the terminal themselves.
func (m *model) showsHandshakeColumn() bool {
	return m.width >= twoColumnWidth
}

// renderRelayCell draws the 经节点 column for one node.
func (m *model) renderRelayCell(node subscription.Node) string {
	if m.measuring[node.Name] {
		return dimStyle.Render(padLeft(measuringMark, relayWidth))
	}
	reading := relayReading(m.invalidatedRelay[node.Name], m.measurements[node.Name].Relay)
	return reading.style.Render(padLeft(reading.cell, relayWidth))
}

// latencyBand is how a latency reading is coloured.
type latencyBand int

const (
	bandFast latencyBand = iota
	bandWarn
	bandSlow
)

// handshakeBand maps a handshake latency onto its colour band.
func handshakeBand(latency time.Duration) latencyBand {
	switch {
	case latency < handshakeFast:
		return bandFast
	case latency < handshakeSlow:
		return bandWarn
	default:
		return bandSlow
	}
}

// relayBand maps a 经节点 latency onto its colour band. The thresholds are wider
// than the handshake ones: a number that includes a real request through a real
// node cannot be compared against a bare TCP handshake.
func relayBand(latency time.Duration) latencyBand {
	switch {
	case latency < relayFast:
		return bandFast
	case latency < relaySlow:
		return bandWarn
	default:
		return bandSlow
	}
}

// bandStyle is the colour a band is drawn in.
func bandStyle(band latencyBand) lipgloss.Style {
	switch band {
	case bandFast:
		return goodStyle
	case bandWarn:
		return warnStyle
	default:
		return errStyle
	}
}

// formatLatency renders a duration the way the list and the status line show it.
//
// It rounds to whole milliseconds and stops there. A loopback handshake can
// honestly measure less than a millisecond, and reporting 1ms for that would be
// inventing a number nobody took; the columns keep their fixed width, so the
// shorter reading costs nothing.
func formatLatency(latency time.Duration) string {
	return fmt.Sprintf("%dms", latency.Round(time.Millisecond).Milliseconds())
}

// truncateText cuts text to at most width cells, ending it with … when it had to
// cut. ansi.Truncate never leaves half a wide character or an unterminated escape
// sequence behind, and it measures exactly the way the renderer does.
func truncateText(text string, width int) string {
	if width <= 0 {
		return ""
	}
	return ansi.Truncate(text, width, "…")
}

// padRight fills text up to a column of exactly width cells. A text wider than the
// column is cut first, silently: a fixed-width cell that grows would push the
// row's tail — the 经节点 number — out of the frame, where the renderer would cut
// it instead.
func padRight(text string, width int) string {
	text = ansi.Truncate(text, width, "")
	if gap := width - ansi.StringWidth(text); gap > 0 {
		return text + strings.Repeat(" ", gap)
	}
	return text
}

func padLeft(text string, width int) string {
	text = ansi.Truncate(text, width, "")
	if gap := width - ansi.StringWidth(text); gap > 0 {
		return strings.Repeat(" ", gap) + text
	}
	return text
}

// renderStatus draws the bottom line: the transient message on the left and the
// cursor node's readings on the right.
//
// The message is what just happened — progress, 已启动, 已取消, an error — and it
// scrolls away with the next one. The readings are not: they are both numbers for
// the node under the cursor, at any width, and they are rebuilt from the model on
// every frame, so moving the cursor, pressing o and a result landing all show up
// without anyone having to remember to refresh them. When the row runs out of
// room the message is what gets cut, because the readings are the requirement.
func (m *model) renderStatus() string {
	readings := m.readings()
	message := m.message()
	style := m.messageStyle()

	width := m.width - ansi.StringWidth(statusIndent)
	if width <= 0 {
		return statusIndent + truncatePlain(message, width)
	}
	if len(readings) == 0 {
		return statusIndent + style.Render(truncatePlain(message, width))
	}

	needed := readingsWidth(readings)
	if needed >= width {
		// Even on its own the readings do not fit: they are cut and the message
		// gives way entirely.
		return statusIndent + renderReadings(readings, width)
	}

	text := truncatePlain(message, width-needed-1)
	gap := width - ansi.StringWidth(text) - needed
	return statusIndent + style.Render(text) + strings.Repeat(" ", gap) + renderReadings(readings, needed)
}

// message is the transient left-hand segment of the status line. It goes
// through displayText for the same reason the list does: a node named in it may
// carry a flag or emoji, and the line's width must not depend on how the
// terminal draws one.
func (m *model) message() string {
	if m.searching {
		return displayText("搜索: "+m.query) + "█"
	}
	return displayText(m.status)
}

// messageStyle is how the message is drawn: an error is red, the search box has
// its own colour, and everything else is the quiet grey of secondary text.
func (m *model) messageStyle() lipgloss.Style {
	switch {
	case m.searching:
		return searchBox
	case m.failing:
		return errStyle
	default:
		return statusStyle
	}
}

// readings is both readings for the node under the cursor: what the status line
// is required to carry at every width.
func (m *model) readings() []reading {
	node, ok := m.current()
	if !ok {
		return nil
	}
	result := m.measurements[node.Name]
	return []reading{
		handshakeReading(result.Handshake),
		relayReading(m.invalidatedRelay[node.Name], result.Relay),
	}
}

// readingsWidth is the plain display width the readings need, separator included.
func readingsWidth(parts []reading) int {
	width := 0
	for index, part := range parts {
		if index > 0 {
			width += ansi.StringWidth(readingsSeparator)
		}
		width += ansi.StringWidth(part.segment)
	}
	return width
}

// renderReadings draws the readings cut to width, left to right: a column that
// does not fit at all is dropped with its label, and the last one is cut where the
// row ends.
func renderReadings(parts []reading, width int) string {
	var builder strings.Builder
	left := width
	for index, part := range parts {
		if left <= 0 {
			break
		}
		if index > 0 {
			separatorWidth := ansi.StringWidth(readingsSeparator)
			if separatorWidth > left {
				break
			}
			builder.WriteString(dimStyle.Render(readingsSeparator))
			left -= separatorWidth
		}
		text := part.segment
		if ansi.StringWidth(text) > left {
			text = ansi.Truncate(text, left, "…")
		}
		builder.WriteString(part.style.Render(text))
		left -= ansi.StringWidth(text)
	}
	return builder.String()
}

// helpHint is one key hint on the bottom line. rank names the order they give
// way in, highest first: the hints that matter least for getting out of a
// screen go before the ones that matter most.
type helpHint struct {
	text string
	rank int
}

// helpHints are the key hints in display order.
//
// Quitting is rank 0, so it is never dropped: a user who cannot see q has no way
// off the alt screen. The --keep reminder is rank 90 because it only explains an
// exit, and the exit hint survives without it.
var helpHints = []helpHint{
	{text: "↑↓/jk 移动", rank: 60},
	{text: "/ 搜索", rank: 30},
	{text: "o 排序", rank: 70},
	{text: "t 测延迟", rank: 20},
	{text: "T 测全部", rank: 50},
	{text: "Enter 启动/切换", rank: 10},
	{text: "s 停止/启动", rank: 40},
	{text: "r 重启", rank: 80},
	{text: "q 退出", rank: 0},
}

// helpSeparator sits between two hints.
const helpSeparator = "  "

// keepHint explains that --keep leaves the core behind; it is shown last and
// dropped first.
const keepHint = "--keep 保留内核"

// renderHelp draws the key hints, dropping the highest-ranked ones until the
// line fits. Narrow terminals therefore lose 重启 and 排序 before they lose the
// hint that says how to quit.
func (m *model) renderHelp() string {
	width := m.width - 2
	if width <= 0 {
		return ""
	}

	hints := helpHints
	if m.keep {
		hints = append(append([]helpHint(nil), helpHints...), helpHint{text: keepHint, rank: 90})
	}
	shown := make([]bool, len(hints))
	for index := range shown {
		shown[index] = true
	}

	for {
		line := joinHints(hints, shown)
		if ansi.StringWidth(line) <= width {
			return dimStyle.Render("  " + line)
		}
		victim := -1
		for index, hint := range hints {
			if !shown[index] || hint.rank == 0 {
				continue
			}
			if victim < 0 || hint.rank > hints[victim].rank {
				victim = index
			}
		}
		if victim < 0 {
			// Only the hints that cannot be dropped are left.
			return dimStyle.Render("  " + truncatePlain(line, width))
		}
		shown[victim] = false
	}
}

// joinHints renders the shown hints in display order.
func joinHints(hints []helpHint, shown []bool) string {
	parts := make([]string, 0, len(hints))
	for index, hint := range hints {
		if shown[index] {
			parts = append(parts, hint.text)
		}
	}
	return strings.Join(parts, helpSeparator)
}

func (m *model) renderFarewell() string {
	return "\n  " + statusStyle.Render("正在停止内核…") + "\n"
}

// spread left- and right-aligns two strings within width. Either may carry colour
// escapes: the width is measured the way the renderer measures it, so a styled
// title costs its text and not its escape sequences.
func spread(left, right string, width int) string {
	leftWidth := ansi.StringWidth(left)
	rightWidth := ansi.StringWidth(right)
	gap := width - leftWidth - rightWidth
	if gap < 1 {
		// The right-hand text gives way first, but the left must not run past the
		// terminal either.
		return truncatePlain(left, width)
	}
	return left + strings.Repeat(" ", gap) + right
}

func truncatePlain(text string, width int) string {
	if width <= 0 {
		return ""
	}
	return ansi.Truncate(text, width, "…")
}

func listenLabel(listen string, port int, allowLAN bool) string {
	host := listen
	if host == "" {
		host = "127.0.0.1"
	}
	// Only advertise LAN exposure when the address actually reaches off-box.
	if allowLAN && !core.IsLoopbackListen(host) {
		return fmt.Sprintf("%s:%d (LAN)", host, port)
	}
	return fmt.Sprintf("%s:%d", host, port)
}

func filepathBase(path string) string {
	if path == "" {
		return ""
	}
	if index := strings.LastIndexAny(path, "/\\"); index >= 0 {
		return path[index+1:]
	}
	return path
}
