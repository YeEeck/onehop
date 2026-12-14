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
	"github.com/mattn/go-runewidth"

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
		session:      opts.Session,
		nodes:        opts.Session.Nodes(),
		config:       opts.ConfigPath,
		listen:       opts.Listen,
		port:         opts.Port,
		coreName:     opts.CoreName,
		allowLAN:     opts.AllowLAN,
		keep:         opts.KeepOnExit,
		warnings:     opts.Warnings,
		width:        80,
		height:       24,
		state:        opts.Session.State(),
		measurements: make(map[string]core.Measurement),
		measuring:    make(map[string]bool),
		staleRelay:   make(map[string]bool),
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
	// staleRelay marks the nodes whose 经节点 number was produced by a core that
	// has since stopped. The number stays on screen, dimmed: it is a fact about
	// the core that measured it, not about the core that runs now.
	staleRelay map[string]bool
	// run is the measurement batch in flight, or nil. gen numbers the batches so
	// a cancelled one cannot write over the batch that replaced it.
	run *measureRun
	gen int

	// order is how the rows are arranged. It is not re-applied when a result
	// arrives: the rows are rebuilt when the user presses o and when a batch
	// ends, so the list cannot reshuffle itself under an in-flight … marker.
	order sortOrder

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

// measuredMsg carries one node's fresh measurement back to the UI. gen ties it
// to the batch that produced it: a cancelled batch's last results must not write
// over the batch that replaced it.
type measuredMsg struct {
	gen    int
	result core.Measurement
}

// measureDoneMsg means a batch's channel is closed, so every node it was going
// to measure has had its answer (or the batch was cancelled and stopped).
type measureDoneMsg struct{ gen int }

// measureRun is one measurement batch: the results still to come, the cancel
// that stops it, and the bookkeeping the status line shows.
type measureRun struct {
	gen     int
	total   int
	done    int
	results <-chan core.Measurement
	cancel  context.CancelFunc
}

type quitMsg struct{ err error }

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case pollMsg:
		m.state = m.session.State()
		return m, tea.Tick(crashPollInterval, func(t time.Time) tea.Msg { return pollMsg{} })

	case startedMsg:
		m.busy = false
		m.state = m.session.State()
		if msg.err != nil {
			m.fail(msg.err.Error())
		} else {
			// A new core has measured nothing through any node yet; the handshake
			// numbers stay, because they never involved a core.
			m.clearRelay()
			m.failing = false
			m.status = fmt.Sprintf("已启动: %s（%s）", msg.node, m.state.ProxyAddr)
		}
		return m, nil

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
		// The core every 经节点 number came from is gone: stop asking it, and keep
		// what it already said only as a memory that no longer holds.
		m.cancelMeasure()
		stale := m.markRelayStale()
		if msg.err != nil {
			m.fail(msg.err.Error())
			return m, nil
		}
		m.failing = false
		if stale > 0 {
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
		if msg.err != nil {
			m.fail("重启失败: " + msg.err.Error())
		} else {
			m.clearRelay()
			m.failing = false
			m.status = fmt.Sprintf("已重启: %s", msg.node)
		}
		return m, nil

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
		m.move(-m.listHeight())
		return m, nil
	case "pgdown":
		m.move(m.listHeight())
		return m, nil
	case "home", "g":
		m.cursor = 0
		return m, nil
	case "end", "G":
		if len(m.visible) > 0 {
			m.cursor = len(m.visible) - 1
		}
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
		m.move(-m.listHeight())
		return m, nil
	case "pgdown":
		m.move(m.listHeight())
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
	m.gen++

	ctx, cancel := context.WithCancel(context.Background())
	m.measuring = make(map[string]bool, len(names))
	for _, name := range names {
		m.measuring[name] = true
	}
	m.run = &measureRun{
		gen:     m.gen,
		total:   len(names),
		results: m.session.MeasureMany(ctx, names),
		cancel:  cancel,
	}

	m.failing = false
	if m.run.total == 1 {
		m.status = "正在测延迟 → " + names[0]
	} else {
		m.status = m.progress()
	}
	return m.nextResultCmd()
}

// nextResultCmd reads one result out of the batch. A Bubble Tea command returns
// exactly one message, so the update loop arms this again after every result and
// the channel's close becomes measureDoneMsg.
func (m *model) nextResultCmd() tea.Cmd {
	run := m.run
	return func() tea.Msg {
		result, ok := <-run.results
		if !ok {
			return measureDoneMsg{gen: run.gen}
		}
		return measuredMsg{gen: run.gen, result: result}
	}
}

// progress is what the status line says while a multi-node batch runs.
func (m *model) progress() string {
	return fmt.Sprintf("正在测试 %d/%d", m.run.done, m.run.total)
}

// handleMeasured files one arriving result. A result from a batch that was
// cancelled or replaced is dropped: the newer batch is the one the user is
// watching, and its numbers must not be overwritten by the older batch's stragglers.
func (m *model) handleMeasured(msg measuredMsg) (tea.Model, tea.Cmd) {
	if m.run == nil || msg.gen != m.run.gen {
		return m, nil
	}
	delete(m.measuring, msg.result.Node)
	delete(m.staleRelay, msg.result.Node)
	m.measurements[msg.result.Node] = msg.result
	m.run.done++

	if m.run.total == 1 {
		// A one-node batch is the single measurement: the status line carries both
		// readings, exactly as it did before batches existed.
		m.showMeasurement(msg.result)
	} else {
		m.status = m.progress()
	}
	return m, m.nextResultCmd()
}

// handleMeasureDone closes out a batch whose channel is finished.
func (m *model) handleMeasureDone(msg measureDoneMsg) (tea.Model, tea.Cmd) {
	if m.run == nil || msg.gen != m.run.gen {
		return m, nil
	}
	done, total := m.run.done, m.run.total
	m.cancelMeasure()

	// A one-node batch is the single measurement, and its reading is already the
	// status line; a "完成" line would only throw that reading away.
	if total > 1 {
		m.failing = false
		m.status = fmt.Sprintf("测试完成 %d/%d", done, total)
	}
	return m, nil
}

// cancelBatch stops a running batch and says how far it got.
func (m *model) cancelBatch() (tea.Model, tea.Cmd) {
	if m.run == nil {
		return m, nil
	}
	done, total := m.run.done, m.run.total
	m.cancelMeasure()
	m.failing = false
	m.status = fmt.Sprintf("已取消测试（已测 %d/%d）", done, total)
	return m, nil
}

// cancelMeasure stops the batch in flight, if any, and forgets it. Whatever it
// already reported stays on screen: the numbers were real when they were taken.
//
// A batch ending — finished or cancelled — is also the one moment besides o when
// the rows are allowed to move: the numbers it produced are final, so the order
// is rebuilt once, here, instead of between two results.
func (m *model) cancelMeasure() {
	if m.run == nil {
		return
	}
	m.run.cancel()
	m.run = nil
	m.measuring = make(map[string]bool)
	m.applyFilter()
}

// clearRelay forgets every 经节点 result, keeping the handshake numbers: a core
// that has just (re)started has measured nothing through any node, and a number
// from the previous core would be read as this one's.
func (m *model) clearRelay() {
	for name, result := range m.measurements {
		result.Relay = core.RelayResult{}
		m.measurements[name] = result
	}
	m.staleRelay = make(map[string]bool)
}

// markRelayStale flags the 经节点 results that the core which just stopped
// produced, and reports how many it flagged.
func (m *model) markRelayStale() int {
	stale := 0
	for name, result := range m.measurements {
		switch result.Relay.Verdict {
		case core.VerdictMeasured, core.VerdictFailed:
			m.staleRelay[name] = true
			stale++
		}
	}
	return stale
}

// showMeasurement puts one node's readings in the status line, both values
// always, so the narrow layout never hides half the answer. The node name is
// appended when the cursor has moved elsewhere meanwhile, so a number is never
// attributed to the wrong row.
func (m *model) showMeasurement(result core.Measurement) {
	text := "握手 " + handshakeReading(result.Handshake) + " · 经节点 " + relayReading(result.Relay)
	if current, ok := m.current(); !ok || current.Name != result.Node {
		text += " · " + result.Node
	}
	if result.Handshake.Verdict == core.VerdictFailed || result.Relay.Verdict == core.VerdictFailed {
		m.fail(text)
		return
	}
	m.failing = false
	m.status = text
}

// relayReading renders a 经节点延迟 result as the words the status line uses.
//
// The reasons for having no number are spelled out differently on purpose: a
// stopped core is something the user can fix, an unsupported backend is not, and
// neither is a failure of the node.
func relayReading(result core.RelayResult) string {
	switch result.Verdict {
	case core.VerdictMeasured:
		return formatLatency(result.Latency)
	case core.VerdictFailed:
		if result.Err != nil {
			return "经节点失败: " + result.Err.Error()
		}
		return "经节点失败"
	case core.VerdictUnsupported:
		return "不支持"
	case core.VerdictNeedsCore:
		return "需要先启动内核"
	case core.VerdictNotApplicable:
		return "不适用"
	default:
		return "未测"
	}
}

// handshakeReading renders a handshake result as the words the status line uses.
func handshakeReading(result core.HandshakeResult) string {
	switch result.Verdict {
	case core.VerdictMeasured:
		return formatLatency(result.Latency)
	case core.VerdictFailed:
		if result.Err != nil {
			return result.Err.Error()
		}
		return "连接失败"
	case core.VerdictNotApplicable:
		return "不适用（UDP 传输节点）"
	default:
		return "未测"
	}
}

func (m *model) quit() (tea.Model, tea.Cmd) {
	if m.quitting {
		return m, nil
	}
	// Nothing may outlive the screen: a batch still in flight would otherwise keep
	// talking to a core that is about to be stopped, and quitting never waits for
	// a measurement to finish.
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

func (m *model) cursorClamp(value int) {
	if len(m.visible) == 0 {
		m.cursor = 0
		return
	}
	if value < 0 {
		value = 0
	}
	if value >= len(m.visible) {
		value = len(m.visible) - 1
	}
	m.cursor = value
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
	if strings.Contains(strings.ToLower(node.Type), needle) {
		return true
	}
	return strings.Contains(strings.ToLower(node.Server), needle)
}

func (m *model) listHeight() int {
	// header (3) + footer (2) + search line (1)
	reserved := 6
	if m.showsHandshakeColumn() || m.showsRelayColumn() {
		// The column header takes one of the rows the list can use.
		reserved++
	}
	height := m.height - reserved
	if height < 3 {
		height = 3
	}
	return height
}

func (m *model) View() string {
	if m.quitting && m.busy {
		return m.renderFarewell()
	}

	var out strings.Builder
	out.WriteString(m.renderHeader())
	out.WriteString("\n\n")
	out.WriteString(m.renderList())
	out.WriteString("\n")
	out.WriteString(m.renderStatus())
	out.WriteString("\n")
	out.WriteString(m.renderHelp())
	return out.String()
}

func (m *model) renderHeader() string {
	state := m.state
	title := titleStyle.Render("onehop")
	badge := dimStyle.Render(m.coreName)

	mode := listenLabel(m.listen, m.port, m.allowLAN)
	left := fmt.Sprintf("%s %s  ·  %d 个节点", title, badge, len(m.nodes))
	right := fmt.Sprintf("监听 %s", mode)
	line := spread(left, right, m.width)

	second := dimStyle.Render(filepathBase(m.config))
	if state.Running {
		third := activeStyle.Render("● " + state.Node + "  " + state.ProxyAddr)
		return line + "\n" + second + "\n" + third
	}
	return line + "\n" + second + "\n" + dimStyle.Render("○ 未启动")
}

// renderList draws the window of visible nodes plus a scroll indicator.
func (m *model) renderList() string {
	if len(m.visible) == 0 {
		return dimStyle.Render("  （没有匹配的节点）") + "\n"
	}

	height := m.listHeight()
	start := 0
	if m.cursor >= height {
		start = m.cursor - height + 1
	}
	end := start + height
	if end > len(m.visible) {
		end = len(m.visible)
	}

	activeName := ""
	if m.state.Running {
		activeName = m.state.Node
	}
	indexWidth := len(fmt.Sprintf("%d", len(m.nodes)))

	var builder strings.Builder
	if m.showsHandshakeColumn() || m.showsRelayColumn() {
		builder.WriteString(m.renderColumnHeader())
		builder.WriteString("\n")
	}
	for position := start; position < end; position++ {
		node := m.nodes[m.visible[position]]
		builder.WriteString(m.renderRow(node, m.visible[position], indexWidth, position == m.cursor, node.Name == activeName))
		builder.WriteString("\n")
	}
	if len(m.visible) > height {
		builder.WriteString(dimStyle.Render(fmt.Sprintf("  … %d/%d", m.cursor+1, len(m.visible))))
	} else if end < len(m.visible) {
		builder.WriteString(dimStyle.Render(fmt.Sprintf("  … 还有 %d 个", len(m.visible)-end)))
	}
	return builder.String()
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

	// Type and address get bounded columns; the name absorbs the remainder.
	address := node.Address()
	addrWidth := runewidth.StringWidth(address)
	if limit := m.width / 3; addrWidth > limit {
		addrWidth = limit
	}
	typeWidth := runewidth.StringWidth(node.Type)
	if typeWidth > 12 {
		typeWidth = 12
	}

	const gaps = 8 // gutter(2) + mark(2) + four single-space separators before the numbers
	nameWidth := m.width - (gaps + indexWidth + typeWidth + addrWidth + m.numericWidth())
	if nameWidth < minNameWidth {
		nameWidth = minNameWidth
	}

	name := padRight(runewidth.Truncate(node.Name, nameWidth, "…"), nameWidth)
	typeText := padRight(runewidth.Truncate(node.Type, typeWidth, "…"), typeWidth)
	addrText := padLeft(runewidth.Truncate(address, addrWidth, "…"), addrWidth)

	return gutter + mark + index + " " + name + " " + dimStyle.Render(typeText) + " " + addrText + m.renderNumbers(node)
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
	if m.showsRelayColumn() {
		builder.WriteString(" ")
		builder.WriteString(m.renderRelayCell(node))
	}
	return builder.String()
}

// numericWidth is the display width renderNumbers needs, separators included.
func (m *model) numericWidth() int {
	width := 0
	if m.showsHandshakeColumn() {
		width += 1 + handshakeWidth
	}
	if m.showsRelayColumn() {
		width += 1 + relayWidth
	}
	return width
}

// renderHandshakeCell draws the 握手 column for one node: 未测 and 不适用 are
// both "—" (an unmeasured node and a UDP 传输节点 are equally not-broken),
// 进行中 is "…", success is the millisecond count, and failure is "✗".
func (m *model) renderHandshakeCell(node subscription.Node) string {
	if m.measuring[node.Name] {
		return dimStyle.Render(padLeft("…", handshakeWidth))
	}
	result, ok := m.measurements[node.Name]
	if !ok {
		return dimStyle.Render(padLeft("—", handshakeWidth))
	}
	switch result.Handshake.Verdict {
	case core.VerdictMeasured:
		text := padLeft(formatLatency(result.Handshake.Latency), handshakeWidth)
		return bandStyle(handshakeBand(result.Handshake.Latency)).Render(text)
	case core.VerdictFailed:
		return errStyle.Render(padLeft("✗", handshakeWidth))
	default:
		return dimStyle.Render(padLeft("—", handshakeWidth))
	}
}

// renderColumnHeader labels the numeric columns above the rows. Each label is
// right-aligned inside its own column, so it sits over the cells it names.
func (m *model) renderColumnHeader() string {
	cells := make([]string, 0, 2)
	if m.showsHandshakeColumn() {
		cells = append(cells, padLeft("握手", handshakeWidth))
	}
	if m.showsRelayColumn() {
		cells = append(cells, padLeft("经节点", relayWidth))
	}
	return dimStyle.Render(padLeft(strings.Join(cells, " "), m.width))
}

// showsHandshakeColumn reports whether the 握手 column is rendered.
//
// It is the column the narrow layout gives up: the 经节点 number is the one that
// decides between two nodes, and on a small terminal seven more cells of node
// name are worth more than a second number. This method and its neighbour are
// the only place the layout is decided — the row, the column header and the
// width budget all ask these two questions instead of measuring the terminal
// themselves.
func (m *model) showsHandshakeColumn() bool {
	return m.width >= twoColumnWidth
}

// showsRelayColumn reports whether the 经节点 column is rendered. It is drawn at
// every width: a list that shows no number at all says nothing about which node
// to pick, which is the whole reason the numbers exist.
func (m *model) showsRelayColumn() bool {
	return true
}

// renderRelayCell draws the 经节点 column for one node.
//
// 未测, 不适用 and 需要内核 are all "—": none of them is a statement about the
// node, and a stopped core is not a broken node. 不支持 is spelled out because
// starting the core will never change it, success is the millisecond count, and
// failure is "✗" — the one state that does blame the node.
func (m *model) renderRelayCell(node subscription.Node) string {
	if m.measuring[node.Name] {
		return dimStyle.Render(padLeft("…", relayWidth))
	}
	result, ok := m.measurements[node.Name]
	if !ok {
		return dimStyle.Render(padLeft("—", relayWidth))
	}
	style := relayCellStyle(m.staleRelay[node.Name], result.Relay)
	return style.Render(relayCellText(result.Relay))
}

// relayCellText is the characters one 经节点 result puts in its column.
func relayCellText(result core.RelayResult) string {
	switch result.Verdict {
	case core.VerdictMeasured:
		return padLeft(formatLatency(result.Latency), relayWidth)
	case core.VerdictFailed:
		return padLeft("✗", relayWidth)
	case core.VerdictUnsupported:
		return padLeft("不支持", relayWidth)
	default:
		return padLeft("—", relayWidth)
	}
}

// relayCellStyle is the style a 经节点 cell is drawn in.
//
// 失效 wins over everything: a number produced by a core that has stopped keeps
// its digits but loses its colour and its alarm, because it no longer describes
// the core that runs now.
func relayCellStyle(stale bool, result core.RelayResult) lipgloss.Style {
	switch {
	case stale:
		return dimStyle
	case result.Verdict == core.VerdictMeasured:
		return bandStyle(relayBand(result.Latency))
	case result.Verdict == core.VerdictFailed:
		return errStyle
	default:
		return dimStyle
	}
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
func formatLatency(latency time.Duration) string {
	ms := latency.Round(time.Millisecond).Milliseconds()
	if ms < 1 {
		// A sub-millisecond loopback handshake is still a real reading.
		ms = 1
	}
	return fmt.Sprintf("%dms", ms)
}

func padRight(text string, width int) string {
	if gap := width - runewidth.StringWidth(text); gap > 0 {
		return text + strings.Repeat(" ", gap)
	}
	return text
}

func padLeft(text string, width int) string {
	if gap := width - runewidth.StringWidth(text); gap > 0 {
		return strings.Repeat(" ", gap) + text
	}
	return text
}

func (m *model) renderStatus() string {
	if m.searching {
		return searchBox.Render("搜索: " + m.query + "█")
	}
	text := truncatePlain(m.status, m.width-2)
	if m.failing {
		return "  " + errStyle.Render(text)
	}
	return "  " + statusStyle.Render(text)
}

func (m *model) renderHelp() string {
	keys := "↑↓/jk 移动  / 搜索  o 排序  t 测延迟  T 测全部  Enter 启动/切换  s 停止/启动  r 重启  q 退出"
	if m.keep {
		keys += "（--keep 保留内核）"
	}
	return dimStyle.Render("  " + truncatePlain(keys, m.width-2))
}

func (m *model) renderFarewell() string {
	return "\n  " + statusStyle.Render("正在停止内核…") + "\n"
}

// spread left- and right-aligns two strings within width.
func spread(left, right string, width int) string {
	leftWidth := runewidth.StringWidth(left)
	rightWidth := runewidth.StringWidth(right)
	gap := width - leftWidth - rightWidth
	if gap < 1 {
		return left
	}
	return left + strings.Repeat(" ", gap) + right
}

func truncatePlain(text string, width int) string {
	if width <= 0 {
		return ""
	}
	return runewidth.Truncate(text, width, "…")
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
