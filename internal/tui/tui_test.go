package tui

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"onehop/internal/core"
	"onehop/internal/probe"
	"onehop/internal/subscription"
)

// fakeSession records what the UI asked for, so tests can assert on intent
// without touching a real engine.
type fakeSession struct {
	nodes    []subscription.Node
	selected string
	running  bool
	addr     string

	started   []string
	switched  []string
	stopped   int
	restarted []string

	// batches records every set of names the UI asked to measure, in order, and
	// batchCtx is the context of the latest one, so a test can prove the UI
	// cancelled it.
	batches  [][]string
	batchCtx context.Context

	// trafficCtxs records every 实时流量 observation's context and
	// trafficStreams holds the channels they returned, so a test can feed
	// states and prove a cancelled observation was abandoned.
	trafficCtxs    []context.Context
	trafficStreams []chan core.TrafficUpdate

	// results overrides what a measurement returns; a node without an entry
	// is reported as a 12ms handshake and a 245ms 经节点延迟.
	results map[string]core.Measurement
}

func (f *fakeSession) Nodes() []subscription.Node { return f.nodes }
func (f *fakeSession) Selected() string           { return f.selected }
func (f *fakeSession) Running() bool              { return f.running }

func (f *fakeSession) State() core.State {
	return core.State{Running: f.running, Node: f.selected, ProxyAddr: f.addr}
}

func (f *fakeSession) Start(_ context.Context, node string) error {
	f.started = append(f.started, node)
	f.selected = node
	f.running = true
	f.addr = "127.0.0.1:7890"
	return nil
}

func (f *fakeSession) Switch(node string) error {
	f.switched = append(f.switched, node)
	f.selected = node
	return nil
}

func (f *fakeSession) Stop(context.Context) error {
	f.stopped++
	f.running = false
	return nil
}

func (f *fakeSession) Restart(_ context.Context, node string) error {
	f.restarted = append(f.restarted, node)
	f.selected = node
	f.running = true
	return nil
}

// MeasureMany hands back a channel already holding one result per name, closed.
//
// Filling it up front keeps the tests independent of timing: the UI reads the
// same results in the same order on every run, and a test that wants to sit
// between two results simply holds the message it was handed.
func (f *fakeSession) MeasureMany(ctx context.Context, names []string) <-chan core.Measurement {
	f.batches = append(f.batches, append([]string(nil), names...))
	f.batchCtx = ctx

	results := make(chan core.Measurement, len(names))
	for _, name := range names {
		results <- f.result(name)
	}
	close(results)
	return results
}

// result is what one node measures as.
func (f *fakeSession) result(name string) core.Measurement {
	if result, ok := f.results[name]; ok {
		return result
	}
	return core.Measurement{
		Node:      name,
		Handshake: core.HandshakeResult{Verdict: core.VerdictMeasured, Latency: 12 * time.Millisecond},
		Relay:     core.RelayResult{Verdict: core.VerdictMeasured, Latency: 245 * time.Millisecond},
	}
}

// WatchTraffic hands back a channel a test drives by hand. It stays open until
// the test says otherwise, so a late state can race a newer observation the way
// a real cancelled stream would.
func (f *fakeSession) WatchTraffic(ctx context.Context) <-chan core.TrafficUpdate {
	f.trafficCtxs = append(f.trafficCtxs, ctx)
	stream := make(chan core.TrafficUpdate, 16)
	f.trafficStreams = append(f.trafficStreams, stream)
	return stream
}

func testNodes() []subscription.Node {
	return []subscription.Node{
		{Name: "HK-01", Type: "ss", Server: "203.0.113.10", Port: 8388},
		{Name: "JP-01", Type: "vmess", Server: "203.0.113.20", Port: 443},
		{Name: "SG-01", Type: "trojan", Server: "203.0.113.30", Port: 443},
	}
}

func newTestModel(t *testing.T, session Session, keep bool) *model {
	t.Helper()
	m := newModel(Options{
		Session:    session,
		ConfigPath: "/tmp/airport.yaml",
		Listen:     "127.0.0.1",
		Port:       7890,
		CoreName:   "mihomo",
		KeepOnExit: keep,
	})
	m.width, m.height = 100, 24
	return m
}

func TestViewListsEveryNode(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)
	view := m.View()

	for _, node := range testNodes() {
		if !strings.Contains(view, node.Name) {
			t.Errorf("view 缺少节点 %q", node.Name)
		}
	}
	if !strings.Contains(view, "127.0.0.1:7890") {
		t.Error("view 缺少监听地址")
	}
	if !strings.Contains(view, "3 个节点") {
		t.Error("view 缺少节点计数")
	}
}

func TestViewShowsActiveNode(t *testing.T) {
	session := &fakeSession{nodes: testNodes(), running: true, selected: "JP-01", addr: "127.0.0.1:7890"}
	m := newTestModel(t, session, false)
	view := m.View()

	if !strings.Contains(view, "● JP-01") {
		t.Errorf("运行中的节点应当标记为 ●，实际 view:\n%s", view)
	}
}

func TestSearchFiltersVisibleNodes(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)

	m.searching = true
	m.query = "jp"
	m.applyFilter()

	if len(m.visible) != 1 {
		t.Fatalf("过滤后应当只剩 1 个节点，实际 %d", len(m.visible))
	}
	if m.nodes[m.visible[0]].Name != "JP-01" {
		t.Fatalf("过滤结果错误: %v", m.nodes[m.visible[0]].Name)
	}

	// Esc clears the filter and restores the full list.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if len(m.visible) != len(m.nodes) {
		t.Fatalf("Esc 之后应当恢复全部节点，实际 %d", len(m.visible))
	}
	if m.searching {
		t.Fatal("Esc 之后应当退出搜索模式")
	}
}

func TestSearchMatchesTypeAndServer(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)

	m.query = "trojan"
	m.applyFilter()
	if len(m.visible) != 1 || m.nodes[m.visible[0]].Name != "SG-01" {
		t.Fatalf("按类型搜索失败: %v", m.visible)
	}

	m.query = "203.0.113.20"
	m.applyFilter()
	if len(m.visible) != 1 || m.nodes[m.visible[0]].Name != "JP-01" {
		t.Fatalf("按地址搜索失败: %v", m.visible)
	}
}

func TestCursorClampsAtBothEnds(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)

	m.cursorClamp(-5)
	if m.cursor != 0 {
		t.Fatalf("上越界后 cursor = %d, want 0", m.cursor)
	}
	m.cursorClamp(99)
	if m.cursor != 2 {
		t.Fatalf("下越界后 cursor = %d, want 2", m.cursor)
	}
}

func TestEnterStartsCoreWhenIdle(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("Enter 应当返回一个启动命令")
	}

	msg := cmd()
	if started, ok := msg.(startedMsg); !ok || started.err != nil {
		t.Fatalf("启动消息异常: %#v", msg)
	}
	if len(session.started) != 1 || session.started[0] != "HK-01" {
		t.Fatalf("应当启动首个节点 HK-01，实际: %v", session.started)
	}
}

func TestEnterSwitchesWhenRunning(t *testing.T) {
	session := &fakeSession{nodes: testNodes(), running: true, selected: "HK-01", addr: "127.0.0.1:7890"}
	m := newTestModel(t, session, false)
	m.cursor = 2 // SG-01

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("Enter 应当返回切换命令")
	}
	msg := cmd()
	if switched, ok := msg.(switchedMsg); !ok || switched.err != nil {
		t.Fatalf("切换消息异常: %#v", msg)
	}
	if len(session.switched) != 1 || session.switched[0] != "SG-01" {
		t.Fatalf("应当切换到 SG-01，实际: %v", session.switched)
	}
	if len(session.started) != 0 {
		t.Fatal("切换节点不应重启内核")
	}
}

func TestEnterOnRunningNodeIsNoOp(t *testing.T) {
	session := &fakeSession{nodes: testNodes(), running: true, selected: "HK-01", addr: "127.0.0.1:7890"}
	m := newTestModel(t, session, false)

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil {
		t.Fatal("选中的节点已在运行时不应产生命令")
	}
	if len(session.switched) != 0 || len(session.started) != 0 {
		t.Fatal("不应有副作用")
	}
}

func TestToggleStopsWhenRunning(t *testing.T) {
	session := &fakeSession{nodes: testNodes(), running: true, selected: "HK-01", addr: "127.0.0.1:7890"}
	m := newTestModel(t, session, false)

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	if cmd == nil {
		t.Fatal("s 应当返回停止命令")
	}
	if _, ok := cmd().(stoppedMsg); !ok {
		t.Fatal("应当返回 stoppedMsg")
	}
	if session.stopped != 1 {
		t.Fatalf("应当停止一次，实际 %d", session.stopped)
	}
}

func TestQuitStopsCoreByDefault(t *testing.T) {
	session := &fakeSession{nodes: testNodes(), running: true, selected: "HK-01", addr: "127.0.0.1:7890"}
	m := newTestModel(t, session, false)

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	if cmd == nil {
		t.Fatal("q 应当先停内核再退出")
	}
	if _, ok := cmd().(quitMsg); !ok {
		t.Fatal("应当返回 quitMsg")
	}
	if session.stopped != 1 {
		t.Fatalf("退出时应当停止内核，实际 stop 次数 %d", session.stopped)
	}
}

func TestQuitWithKeepLeavesCoreRunning(t *testing.T) {
	session := &fakeSession{nodes: testNodes(), running: true, selected: "HK-01", addr: "127.0.0.1:7890"}
	m := newTestModel(t, session, true)

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	if cmd == nil {
		t.Fatal("q 应当退出")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("--keep 时应当直接退出，实际: %T", cmd())
	}
	if session.stopped != 0 {
		t.Fatalf("--keep 时不应停止内核，实际 stop 次数 %d", session.stopped)
	}
}

func TestBusyStateIgnoresInput(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	m.busy = true

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil {
		t.Fatal("忙碌时不应接受新的操作")
	}
}

func TestRestartUsesRunningNode(t *testing.T) {
	session := &fakeSession{nodes: testNodes(), running: true, selected: "JP-01", addr: "127.0.0.1:7890"}
	m := newTestModel(t, session, false)

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	if cmd == nil {
		t.Fatal("r 应当返回重启命令")
	}
	if _, ok := cmd().(restartedMsg); !ok {
		t.Fatal("应当返回 restartedMsg")
	}
	if len(session.restarted) != 1 || session.restarted[0] != "JP-01" {
		t.Fatalf("应当重启正在运行的节点，实际: %v", session.restarted)
	}
}

func TestNarrowWidthDoesNotPanic(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)
	for _, width := range []int{20, 40, 80, 200} {
		m.width = width
		if view := m.View(); view == "" {
			t.Fatalf("宽度 %d 时渲染为空", width)
		}
	}

	// The 握手 column keeps its fixed width, so it has to survive any terminal.
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	if cmd == nil {
		t.Fatal("t 应当返回一个测量命令")
	}
	for _, width := range []int{20, 40, 80, 200} {
		m.width = width
		if view := m.View(); view == "" {
			t.Fatalf("测量中宽度 %d 时渲染为空", width)
		}
	}
	m.Update(cmd())
	for _, width := range []int{20, 40, 80, 200} {
		m.width = width
		if view := m.View(); view == "" {
			t.Fatalf("测量后宽度 %d 时渲染为空", width)
		}
	}
}

// TestRenderSnapshot logs the rendered screen so the layout can be reviewed
// without a terminal. Run with -v to see it.
func TestRenderSnapshot(t *testing.T) {
	session := &fakeSession{
		nodes: []subscription.Node{
			{Name: "香港 IEPL 01", Type: "ss", Server: "203.0.113.10", Port: 8388},
			{Name: "日本 东京 BGP", Type: "vmess", Server: "203.0.113.20", Port: 443},
			{Name: "[机场] 美国 洛杉矶 ✈", Type: "trojan", Server: "203.0.113.30", Port: 443},
			{Name: "新加坡 01", Type: "hysteria2", Server: "203.0.113.40", Port: 443},
		},
		running:  true,
		selected: "日本 东京 BGP",
		addr:     "127.0.0.1:7890",
	}
	m := newModel(Options{
		Session:    session,
		ConfigPath: "/home/user/airport.yaml",
		Listen:     "127.0.0.1",
		Port:       7890,
		CoreName:   "mihomo",
	})
	m.width, m.height = 78, 16
	m.status = "已启动: 日本 东京 BGP（127.0.0.1:7890）"
	m.state = session.State()

	t.Log("\n" + m.View())
}

// ansiPattern matches the colour escapes lipgloss emits, so assertions can look
// at the text a user actually reads instead of at renderer details. lipgloss
// drops the escapes when stdout is not a terminal, so this must also be safe on
// plain text.
var ansiPattern = regexp.MustCompile("\u001b\\[[0-9;]*m")

func stripANSI(text string) string { return ansiPattern.ReplaceAllString(text, "") }

// rowLine returns the rendered list row for a node with the colour escapes
// removed. Rows start below the three header lines, so the header cannot be
// mistaken for a row.
func rowLine(t *testing.T, view, name string) string {
	t.Helper()
	lines := strings.Split(stripANSI(view), "\n")
	if len(lines) > 4 {
		lines = lines[4:]
	}
	for _, line := range lines {
		if strings.Contains(line, name) {
			return line
		}
	}
	t.Fatalf("列表里没有 %s 这一行:\n%s", name, view)
	return ""
}

// statusLine is the rendered line between the list and the help: the one the
// user reads as the status line.
func statusLine(t *testing.T, m *model) string {
	t.Helper()
	lines := strings.Split(stripANSI(m.View()), "\n")
	if len(lines) < 2 {
		t.Fatalf("view 太短，没有状态行:\n%s", stripANSI(m.View()))
	}
	return lines[len(lines)-2]
}

// tailCells returns the last n display cells of a rendered line, measured the way
// the renderer measures them: a flag or an emoji is one grapheme cluster, not one
// cell per rune.
func tailCells(line string, n int) string {
	plain := stripANSI(line)
	width := ansi.StringWidth(plain)
	if width <= n {
		return plain
	}
	return ansi.TruncateLeft(plain, width-n, "")
}

// numericCells splits the two numeric columns off the end of a rendered row.
//
// Every character these cells can hold is one display cell wide, so the 握手
// column is exactly handshakeWidth runes of the row's tail.
func numericCells(t *testing.T, row string) (handshake, relay string) {
	t.Helper()
	tail := tailCells(row, handshakeWidth+1+relayWidth)
	if width := ansi.StringWidth(tail); width != handshakeWidth+1+relayWidth {
		t.Fatalf("行太短，放不下两列数字（%d 格）: %q", width, row)
	}
	handshake = strings.TrimSpace(string([]rune(tail)[:handshakeWidth]))
	relay = strings.TrimSpace(tailCells(tail, relayWidth))
	return handshake, relay
}

// pressMeasure presses t, runs the command it returns and feeds the result back
// in, which is what the Bubble Tea runtime does.
func pressMeasure(t *testing.T, m *model) core.Measurement {
	t.Helper()
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	if cmd == nil {
		t.Fatal("t 应当返回一个测量命令")
	}
	msg := cmd()
	measured, ok := msg.(measuredMsg)
	if !ok {
		t.Fatalf("t 应当返回 measuredMsg，实际 %T", msg)
	}
	m.Update(msg)
	return measured.result
}

func TestHandshakeColumnShowsEveryState(t *testing.T) {
	t.Run("未测", func(t *testing.T) {
		m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)
		handshake, relay := numericCells(t, rowLine(t, m.View(), "HK-01"))
		if handshake != "—" {
			t.Errorf("未测时握手列应当是 —，实际 %q", handshake)
		}
		if relay != "—" {
			t.Errorf("没测过时经节点列也应当是 —，实际 %q", relay)
		}
	})

	t.Run("进行中", func(t *testing.T) {
		m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
		if cmd == nil {
			t.Fatal("t 应当返回一个测量命令")
		}
		handshake, relay := numericCells(t, rowLine(t, m.View(), "HK-01"))
		if handshake != "…" || relay != "…" {
			t.Errorf("测量中两列都应当是 …，实际 %q / %q", handshake, relay)
		}
	})

	cases := []struct {
		name       string
		result     core.HandshakeResult
		wantCell   string
		wantStatus string
	}{
		{"成功", core.HandshakeResult{Verdict: core.VerdictMeasured, Latency: 12 * time.Millisecond}, "12ms", "握手 12ms"},
		{"解析失败", core.HandshakeResult{Verdict: core.VerdictFailed, Err: probe.ErrResolveFailed}, "✗", "握手 解析失败"},
		{"超时", core.HandshakeResult{Verdict: core.VerdictFailed, Err: probe.ErrTimeout}, "✗", "握手 超时"},
		{"连接失败", core.HandshakeResult{Verdict: core.VerdictFailed, Err: probe.ErrDialFailed}, "✗", "握手 连接失败"},
		{"不适用", core.HandshakeResult{Verdict: core.VerdictNotApplicable}, "—", "握手 不适用"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			session := &fakeSession{nodes: testNodes(), results: map[string]core.Measurement{
				"HK-01": {Node: "HK-01", Handshake: tc.result},
			}}
			m := newTestModel(t, session, false)
			pressMeasure(t, m)

			handshake, relay := numericCells(t, rowLine(t, m.View(), "HK-01"))
			if handshake != tc.wantCell {
				t.Errorf("握手列应当是 %q，实际 %q", tc.wantCell, handshake)
			}
			// The two columns are independent: a handshake reading says nothing
			// about the relay, which this result does not carry at all.
			if relay != "—" {
				t.Errorf("没有经节点结果时该列应当是 —，实际 %q", relay)
			}
			row := rowLine(t, m.View(), "HK-01")
			if tc.result.Verdict == core.VerdictNotApplicable && strings.Contains(row, "✗") {
				t.Errorf("UDP 传输节点不应出现 ✗，实际 %q", row)
			}
			if view := stripANSI(m.View()); !strings.Contains(view, tc.wantStatus) {
				t.Errorf("状态栏应当包含 %q，实际:\n%s", tc.wantStatus, view)
			}
		})
	}
}

func TestRelayColumnShowsEveryState(t *testing.T) {
	t.Run("进行中", func(t *testing.T) {
		m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
		if cmd == nil {
			t.Fatal("t 应当返回一个测量命令")
		}
		if _, relay := numericCells(t, rowLine(t, m.View(), "HK-01")); relay != "…" {
			t.Errorf("测量中经节点列应当是 …，实际 %q", relay)
		}
	})

	cases := []struct {
		name       string
		result     core.RelayResult
		wantCell   string
		wantStatus string
	}{
		{"成功", core.RelayResult{Verdict: core.VerdictMeasured, Latency: 245 * time.Millisecond}, "245ms", "经节点 245ms"},
		{"失败", core.RelayResult{Verdict: core.VerdictFailed, Err: errors.New("超时")}, "✗", "经节点失败: 超时"},
		{"不支持", core.RelayResult{Verdict: core.VerdictUnsupported}, "不支持", "经节点 不支持"},
		{"需要内核", core.RelayResult{Verdict: core.VerdictNeedsCore}, "—", "经节点 需要先启动内核"},
		{"不适用", core.RelayResult{Verdict: core.VerdictNotApplicable}, "—", "经节点 不适用"},
		{"未测", core.RelayResult{}, "—", "经节点 —"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			session := &fakeSession{nodes: testNodes(), results: map[string]core.Measurement{
				"HK-01": {
					Node:      "HK-01",
					Handshake: core.HandshakeResult{Verdict: core.VerdictMeasured, Latency: 12 * time.Millisecond},
					Relay:     tc.result,
				},
			}}
			m := newTestModel(t, session, false)
			pressMeasure(t, m)

			row := rowLine(t, m.View(), "HK-01")
			handshake, relay := numericCells(t, row)
			if handshake != "12ms" {
				t.Errorf("经节点的结果不应影响握手列，实际 %q", handshake)
			}
			if relay != tc.wantCell {
				t.Errorf("经节点列应当是 %q，实际 %q", tc.wantCell, relay)
			}
			if tc.result.Verdict != core.VerdictFailed && strings.Contains(row, "✗") {
				t.Errorf("没有失败时不应出现 ✗，实际 %q", row)
			}
			view := stripANSI(m.View())
			if !strings.Contains(view, "握手 12ms") {
				t.Errorf("状态栏应当照旧给出握手值:\n%s", view)
			}
			if !strings.Contains(view, tc.wantStatus) {
				t.Errorf("状态栏应当包含 %q，实际:\n%s", tc.wantStatus, view)
			}
		})
	}
}

// TestSubMillisecondReadingsAreShownHonestly pins the number, not a floor: a
// loopback handshake can honestly measure less than a millisecond, and 1ms would
// be a reading nobody took.
func TestSubMillisecondReadingsAreShownHonestly(t *testing.T) {
	session := &fakeSession{nodes: testNodes(), results: map[string]core.Measurement{
		"HK-01": {
			Node:      "HK-01",
			Handshake: core.HandshakeResult{Verdict: core.VerdictMeasured, Latency: 0},
			Relay:     core.RelayResult{Verdict: core.VerdictMeasured, Latency: 300 * time.Microsecond},
		},
	}}
	m := newTestModel(t, session, false)
	pressMeasure(t, m)

	handshake, relay := numericCells(t, rowLine(t, m.View(), "HK-01"))
	if handshake != "0ms" || relay != "0ms" {
		t.Errorf("不足 1ms 的读数应当如实显示 0ms，实际 %q / %q", handshake, relay)
	}
	if line := statusLine(t, m); !strings.Contains(line, "握手 0ms") || !strings.Contains(line, "经节点 0ms") {
		t.Errorf("状态行也应当如实显示 0ms，实际 %q", line)
	}
}

// TestTheMessageGivesWayToTheReadings pins the priority of the two segments: the
// readings are the requirement, so a long message is what gets cut.
func TestTheMessageGivesWayToTheReadings(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)
	pressMeasure(t, m)
	m.status = "已启动: HK-01（127.0.0.1:7890）"

	m.width = 44
	line := statusLine(t, m)
	if !strings.HasSuffix(line, "握手 12ms · 经节点 245ms") {
		t.Errorf("状态行应当以光标节点的读数结尾，实际 %q", line)
	}
	if width := ansi.StringWidth(line); width != m.width {
		t.Errorf("状态行应当正好占满 %d 列，实际 %d 列: %q", m.width, width, line)
	}
	if strings.Contains(line, "127.0.0.1") {
		t.Errorf("放不下时应当截断消息，实际 %q", line)
	}
}

func TestStatusLineCarriesBothReadings(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)
	pressMeasure(t, m)

	if view := stripANSI(m.View()); !strings.Contains(view, "握手 12ms · 经节点 245ms") {
		t.Errorf("状态栏应当对光标节点同时给出两个值，实际:\n%s", view)
	}
}

func TestRelayNeedsARunningCoreAndDoesNotStartOne(t *testing.T) {
	session := &fakeSession{nodes: testNodes(), results: map[string]core.Measurement{
		"HK-01": {
			Node:      "HK-01",
			Handshake: core.HandshakeResult{Verdict: core.VerdictMeasured, Latency: 12 * time.Millisecond},
			Relay:     core.RelayResult{Verdict: core.VerdictNeedsCore},
		},
	}}
	m := newTestModel(t, session, false)

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	if cmd == nil {
		t.Fatal("t 应当返回一个测量命令")
	}
	m.Update(cmd())

	if _, relay := numericCells(t, rowLine(t, m.View(), "HK-01")); relay != "—" {
		t.Errorf("内核没在跑时经节点列应当是 —，实际 %q", relay)
	}
	view := stripANSI(m.View())
	if !strings.Contains(view, "需要先启动内核") {
		t.Errorf("内核没在跑时应当提示经节点需要内核:\n%s", view)
	}
	if len(session.started) != 0 || session.running {
		t.Error("测量不应启动内核")
	}
	if len(session.batches) != 1 || len(session.batches[0]) != 1 {
		t.Fatalf("应当只测光标节点一次，实际 %v", session.batches)
	}
}

func TestTMeasuresOnlyTheCursorNode(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	m.cursor = 1 // JP-01

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	if cmd == nil {
		t.Fatal("t 应当返回一个测量命令")
	}
	if m.busy {
		t.Fatal("测量不应把界面标记为忙碌")
	}
	msg := cmd()
	if measured, ok := msg.(measuredMsg); !ok || measured.result.Node != "JP-01" {
		t.Fatalf("应当测 JP-01，实际 %#v", msg)
	}
	if len(session.batches) != 1 || len(session.batches[0]) != 1 || session.batches[0][0] != "JP-01" {
		t.Fatalf("只应测光标节点一次，实际 %v", session.batches)
	}
}

func TestMeasuringKeepsTheListInteractive(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	if cmd == nil {
		t.Fatal("t 应当返回一个测量命令")
	}

	// Arrows must still move the cursor.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.cursor != 1 {
		t.Fatalf("测量中方向键应当照常移动，实际 cursor = %d", m.cursor)
	}
	if m.busy {
		t.Fatal("测量中不应处于忙碌状态")
	}

	// Search must still open and close.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	if !m.searching {
		t.Fatal("测量中仍应能进入搜索")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.searching {
		t.Fatal("Esc 应当退出搜索")
	}

	// Enter must still start the core.
	_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if startCmd == nil {
		t.Fatal("测量中 Enter 仍应能启动内核")
	}
	if _, ok := startCmd().(startedMsg); !ok {
		t.Fatal("Enter 应当返回 startedMsg")
	}
	if len(session.started) != 1 {
		t.Fatalf("应当启动一次内核，实际 %d", len(session.started))
	}
}

func TestHandshakeResultsFollowTheNodeNameWhenFiltered(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)

	// Measure HK-01, the first row.
	pressMeasure(t, m)
	if handshake, relay := numericCells(t, rowLine(t, m.View(), "HK-01")); handshake != "12ms" || relay != "245ms" {
		t.Fatalf("HK-01 应当显示 12ms / 245ms，实际 %q / %q", handshake, relay)
	}

	// Filter it away: the remaining row must not inherit its readings. Only the
	// list is asked: the status line keeps naming the node it is measuring.
	m.query = "jp"
	m.applyFilter()
	if list := stripANSI(m.renderList()); strings.Contains(list, "HK-01") {
		t.Fatalf("过滤后列表里不应再出现 HK-01:\n%s", list)
	}
	if handshake, relay := numericCells(t, rowLine(t, m.View(), "JP-01")); handshake != "—" || relay != "—" {
		t.Errorf("JP-01 与 HK-01 无关，应当仍未测，实际 %q / %q", handshake, relay)
	}

	// Clearing the filter brings the earlier readings back.
	m.query = ""
	m.applyFilter()
	if handshake, relay := numericCells(t, rowLine(t, m.View(), "HK-01")); handshake != "12ms" || relay != "245ms" {
		t.Errorf("清除过滤后 HK-01 仍应是 12ms / 245ms，实际 %q / %q", handshake, relay)
	}
}

func TestColumnHeadersSitAboveTheirCells(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)
	view := stripANSI(m.View())

	headerIndex, rowIndex := -1, -1
	header := ""
	for index, line := range strings.Split(view, "\n") {
		if headerIndex < 0 && strings.Contains(line, "握手") && strings.Contains(line, "经节点") {
			headerIndex, header = index, line
			if width := ansi.StringWidth(line); width != m.width {
				t.Errorf("列标题应当右对齐到第 %d 列，实际宽度 %d", m.width, width)
			}
		}
		if rowIndex < 0 && strings.Contains(line, "HK-01") {
			rowIndex = index
		}
	}
	if headerIndex < 0 {
		t.Fatalf("列表里应当同时有 握手 与 经节点 列标题:\n%s", view)
	}
	if rowIndex < 0 {
		t.Fatalf("列表里应当有 HK-01 这一行:\n%s", view)
	}
	if headerIndex > rowIndex {
		t.Errorf("列标题应当在节点行之上（标题第 %d 行，节点第 %d 行）", headerIndex, rowIndex)
	}

	// Each label is right-aligned inside its own column, so each ends where its
	// cells end: the relay label at the last column, the handshake label one
	// separator and one relay column earlier.
	if !strings.HasSuffix(header, "经节点") {
		t.Errorf("经节点 标题应当右对齐到最后一列，实际 %q", header)
	}
	handshakeEnd := ansi.StringWidth(header[:strings.Index(header, "握手")]) + ansi.StringWidth("握手")
	if want := m.width - 1 - relayWidth; handshakeEnd != want {
		t.Errorf("握手 标题应当截止在第 %d 列（握手列的右边缘），实际第 %d 列", want, handshakeEnd)
	}
	if !strings.Contains(view, "t 测延迟") {
		t.Error("帮助行应当说明 t 会测延迟")
	}
}

func TestHandshakeColourThresholds(t *testing.T) {
	cases := []struct {
		latency time.Duration
		want    latencyBand
	}{
		{0, bandFast},
		{49 * time.Millisecond, bandFast},
		{50 * time.Millisecond, bandWarn},
		{149 * time.Millisecond, bandWarn},
		{150 * time.Millisecond, bandSlow},
		{3 * time.Second, bandSlow},
	}
	for _, tc := range cases {
		if got := handshakeBand(tc.latency); got != tc.want {
			t.Errorf("%v 应当属于 %v 档，实际 %v", tc.latency, tc.want, got)
		}
	}

	fast := bandStyle(bandFast).GetForeground()
	warn := bandStyle(bandWarn)
	slow := bandStyle(bandSlow).GetForeground()
	if want := goodStyle.GetForeground(); fast != want {
		t.Errorf("快档应当是绿色 %v，实际 %v", want, fast)
	}
	if want := lipgloss.Color("214"); warn.GetForeground() != want {
		t.Errorf("中档应当是黄色 %v，实际 %v", want, warn.GetForeground())
	}
	if want := errStyle.GetForeground(); slow != want {
		t.Errorf("慢档应当是红色 %v，实际 %v", want, slow)
	}
	if fast == slow {
		t.Error("快档与慢档必须是不同颜色")
	}
}

func TestRelayColourThresholds(t *testing.T) {
	cases := []struct {
		latency time.Duration
		want    latencyBand
	}{
		{0, bandFast},
		{99 * time.Millisecond, bandFast},
		{100 * time.Millisecond, bandWarn},
		{299 * time.Millisecond, bandWarn},
		{300 * time.Millisecond, bandSlow},
		{65535 * time.Millisecond, bandSlow},
	}
	for _, tc := range cases {
		if got := relayBand(tc.latency); got != tc.want {
			t.Errorf("%v 应当属于 %v 档，实际 %v", tc.latency, tc.want, got)
		}
	}

	// Both metrics share the palette: green, yellow, red.
	if got, want := bandStyle(relayBand(50*time.Millisecond)).GetForeground(), goodStyle.GetForeground(); got != want {
		t.Errorf("快档应当是绿色 %v，实际 %v", want, got)
	}
	if got, want := bandStyle(relayBand(200*time.Millisecond)).GetForeground(), lipgloss.Color("214"); got != want {
		t.Errorf("中档应当是黄色 %v，实际 %v", want, got)
	}
	if got, want := bandStyle(relayBand(2*time.Second)).GetForeground(), errStyle.GetForeground(); got != want {
		t.Errorf("慢档应当是红色 %v，实际 %v", want, got)
	}
}

func TestMeasureWithoutNodesExplainsItself(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)
	m.query = "nothing-matches"
	m.applyFilter()

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	if cmd != nil {
		t.Fatal("没有可测的节点时不应发起测量")
	}
	if view := stripANSI(m.View()); !strings.Contains(view, "没有可测的节点") {
		t.Errorf("应当提示没有可测的节点:\n%s", view)
	}
}

func TestHelpLineKeepsQuittingVisibleOnEveryWidth(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)

	// Wide: every hint fits, including the ones that give way first.
	m.width = 140
	wide := stripANSI(m.renderHelp())
	for _, want := range []string{"q 退出", "r 重启", "o 排序", "t 测延迟", "T 测全部"} {
		if !strings.Contains(wide, want) {
			t.Errorf("%d 列时应当包含 %q，实际 %q", m.width, want, wide)
		}
	}

	// Narrow: the least useful hints are dropped first, quitting never is.
	m.width = 80
	narrow := stripANSI(m.renderHelp())
	if !strings.Contains(narrow, "q 退出") {
		t.Fatalf("%d 列时退出提示不应被裁掉，实际 %q", m.width, narrow)
	}
	if strings.Contains(narrow, "r 重启") {
		t.Errorf("%d 列时应当先丢掉重启提示，实际 %q", m.width, narrow)
	}
	if ansi.StringWidth(narrow) > m.width-2 {
		t.Errorf("%d 列时提示超过一行: %d 格", m.width, ansi.StringWidth(narrow))
	}
}

func TestHelpLineDropsTheKeepReminderFirst(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, true)

	m.width = 80
	narrow := stripANSI(m.renderHelp())
	if strings.Contains(narrow, "--keep") {
		t.Errorf("%d 列时应当先丢掉 --keep 说明，实际 %q", m.width, narrow)
	}
	if !strings.Contains(narrow, "q 退出") {
		t.Errorf("丢掉 --keep 说明不应连带丢掉退出提示，实际 %q", narrow)
	}

	m.width = 160
	if wide := stripANSI(m.renderHelp()); !strings.Contains(wide, "--keep") {
		t.Errorf("宽终端应当显示 --keep 说明，实际 %q", wide)
	}
}
