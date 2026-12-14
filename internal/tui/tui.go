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
	Measure(ctx context.Context, node string) (core.Measurement, error)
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

// measuredMsg carries one node's fresh measurement back to the UI.
type measuredMsg struct {
	node   string
	result core.Measurement
	err    error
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
		if msg.err != nil {
			m.fail(msg.err.Error())
		} else {
			m.failing = false
			m.status = "已停止"
		}
		return m, nil

	case restartedMsg:
		m.busy = false
		m.state = m.session.State()
		if msg.err != nil {
			m.fail("重启失败: " + msg.err.Error())
		} else {
			m.failing = false
			m.status = fmt.Sprintf("已重启: %s", msg.node)
		}
		return m, nil

	case measuredMsg:
		delete(m.measuring, msg.node)
		if msg.err != nil {
			m.fail("握手失败: " + msg.err.Error())
			return m, nil
		}
		m.measurements[msg.node] = msg.result
		m.showMeasurement(msg.result)
		return m, nil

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
		return m.measure()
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

// measure measures the highlighted node: its handshake, and — when a core is
// running — its 经节点延迟.
//
// It never sets busy: the measurement runs in the background, so moving the
// cursor, searching and starting the core keep working while it is in flight.
// It also never touches the core's lifecycle: a stopped core stays stopped, and
// the relay half then comes back as "needs a core" rather than as a failure.
func (m *model) measure() (tea.Model, tea.Cmd) {
	if m.quitting {
		return m, nil
	}
	node, ok := m.current()
	if !ok {
		m.status = "没有可测的节点"
		return m, nil
	}
	m.measuring[node.Name] = true
	m.status = "正在测延迟 → " + node.Name
	return m, m.measureCmd(node.Name)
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

func (m *model) measureCmd(node string) tea.Cmd {
	session := m.session
	return func() tea.Msg {
		result, err := session.Measure(context.Background(), node)
		return measuredMsg{node: node, result: result, err: err}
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

// applyFilter recomputes the visible index list from the query.
func (m *model) applyFilter() {
	m.visible = m.visible[:0]
	needle := strings.ToLower(strings.TrimSpace(m.query))
	for i, node := range m.nodes {
		if needle == "" || nodeMatches(node, needle) {
			m.visible = append(m.visible, i)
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
	if nameWidth < 8 {
		nameWidth = 8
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

// showsHandshakeColumn reports whether the 握手 column is rendered. The column
// is always present for now; the narrow-terminal layout decides later whether
// it survives a small width.
func (m *model) showsHandshakeColumn() bool {
	return true
}

// showsRelayColumn reports whether the 经节点 column is rendered. Like the
// handshake column it is always present for now, so the row, the header and the
// widths all ask one question that the narrow-terminal layout can answer later.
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
	switch result.Relay.Verdict {
	case core.VerdictMeasured:
		text := padLeft(formatLatency(result.Relay.Latency), relayWidth)
		return bandStyle(relayBand(result.Relay.Latency)).Render(text)
	case core.VerdictFailed:
		return errStyle.Render(padLeft("✗", relayWidth))
	case core.VerdictUnsupported:
		return dimStyle.Render(padLeft("不支持", relayWidth))
	default:
		return dimStyle.Render(padLeft("—", relayWidth))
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
	keys := "↑↓/jk 移动  / 搜索  t 测延迟  Enter 启动/切换  s 停止/启动  r 重启  q 退出"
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
