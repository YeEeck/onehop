package tui

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"onehop/internal/core"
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
