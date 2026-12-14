package tui

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-runewidth"

	"onehop/internal/core"
	"onehop/internal/subscription"
)

// relayNodes is a subscription whose relay readings turn it upside down: the
// last node measures fastest, so a reorder is unmistakable in the rendered list.
func relayNodes() []subscription.Node {
	return []subscription.Node{
		{Name: "HK-01", Type: "ss", Server: "203.0.113.10", Port: 8388},
		{Name: "JP-01", Type: "vmess", Server: "203.0.113.20", Port: 443},
		{Name: "SG-01", Type: "trojan", Server: "203.0.113.30", Port: 443},
		{Name: "JP-02", Type: "vmess", Server: "203.0.113.40", Port: 443},
	}
}

// relayResults is what each node of relayNodes measures as: slowest first in
// subscription order.
func relayResults() map[string]core.Measurement {
	return map[string]core.Measurement{
		"HK-01": measured("HK-01", 300),
		"JP-01": measured("JP-01", 200),
		"SG-01": measured("SG-01", 100),
		"JP-02": measured("JP-02", 50),
	}
}

// measured is a node that answered both probes.
func measured(name string, millis int) core.Measurement {
	return core.Measurement{
		Node:      name,
		Handshake: core.HandshakeResult{Verdict: core.VerdictMeasured, Latency: 12 * time.Millisecond},
		Relay:     core.RelayResult{Verdict: core.VerdictMeasured, Latency: time.Duration(millis) * time.Millisecond},
	}
}

// listNames reads the node names out of the rendered list, top to bottom. It
// renders only the list, so a status line that happens to name a node cannot be
// mistaken for a row.
func listNames(t *testing.T, m *model) []string {
	t.Helper()
	names := make([]string, 0, len(m.visible))
	for _, line := range strings.Split(stripANSI(m.renderList()), "\n") {
		for _, node := range m.nodes {
			if strings.Contains(line, node.Name) {
				names = append(names, node.Name)
				break
			}
		}
	}
	return names
}

// assertListOrder fails unless the rendered rows are want, top to bottom.
func assertListOrder(t *testing.T, m *model, want ...string) {
	t.Helper()
	if got := listNames(t, m); !reflect.DeepEqual(got, want) {
		t.Fatalf("列表顺序应当是 %v，实际 %v", want, got)
	}
}

// cursorNodeName is the node the ▸ marker points at in the rendered list, which
// is what "the cursor follows the node" has to mean on screen.
func cursorNodeName(t *testing.T, m *model) string {
	t.Helper()
	for _, line := range strings.Split(stripANSI(m.renderList()), "\n") {
		if !strings.HasPrefix(line, "▸ ") {
			continue
		}
		for _, node := range m.nodes {
			if strings.Contains(line, node.Name) {
				return node.Name
			}
		}
	}
	t.Fatalf("列表里没有光标行:\n%s", stripANSI(m.renderList()))
	return ""
}

// columnHeader is the rendered line that labels the numeric columns.
func columnHeader(t *testing.T, m *model) string {
	t.Helper()
	for _, line := range strings.Split(stripANSI(m.View()), "\n") {
		if strings.HasSuffix(line, "经节点") {
			return line
		}
	}
	t.Fatalf("列表里没有列标题:\n%s", stripANSI(m.View()))
	return ""
}

// relayCell is the 经节点 cell of a rendered row: its last relayWidth cells.
func relayCell(t *testing.T, row string) string {
	t.Helper()
	tail := tailCells(row, relayWidth)
	if width := runewidth.StringWidth(tail); width != relayWidth {
		t.Fatalf("行太短，放不下经节点列（%d 格）: %q", width, row)
	}
	return strings.TrimSpace(tail)
}

// nameFieldWidth measures the cells the node name takes in a rendered row:
// everything the index gutter, the type and the address do not.
func nameFieldWidth(t *testing.T, m *model, row string) int {
	t.Helper()
	const gutter = 4 // the cursor arrow and the active dot, two cells each
	indexWidth := runewidth.StringWidth(fmt.Sprintf("%d", len(m.nodes)))
	typeStart := strings.Index(row, "ss")
	if typeStart < 0 {
		t.Fatalf("行里找不到类型列: %q", row)
	}
	// gutter + index + separator + name cell + separator
	return runewidth.StringWidth(row[:typeStart]) - gutter - indexWidth - 2
}

func TestOrderIndicesByRelayLatency(t *testing.T) {
	nodes := relayNodes()
	visible := []int{0, 1, 2, 3}

	if got, want := orderIndices(nodes, visible, orderSubscription, relayResults()), visible; !reflect.DeepEqual(got, want) {
		t.Errorf("订阅原顺序应当原样返回 %v，实际 %v", want, got)
	}

	// 50ms, 100ms, 200ms, 300ms: the subscription's last row becomes the first.
	got := orderIndices(nodes, visible, orderRelay, relayResults())
	if want := []int{3, 2, 1, 0}; !reflect.DeepEqual(got, want) {
		t.Errorf("按经节点延迟升序应当是 %v，实际 %v", want, got)
	}
	if want := []int{0, 1, 2, 3}; !reflect.DeepEqual(visible, want) {
		t.Errorf("排序不应改动传进来的下标 %v，实际 %v", want, visible)
	}
}

func TestOrderIndicesPutsNodesWithoutANumberLast(t *testing.T) {
	nodes := []subscription.Node{
		{Name: "UNMEASURED"},
		{Name: "FAST"},
		{Name: "FAILED"},
		{Name: "NOTAPPLICABLE"},
		{Name: "SLOW"},
		{Name: "NEEDSCORE"},
		{Name: "UNSUPPORTED"},
		{Name: "TIE"},
	}
	measurements := map[string]core.Measurement{
		"FAST": measured("FAST", 50),
		"SLOW": measured("SLOW", 400),
		"TIE":  measured("TIE", 400),
		"FAILED": {Node: "FAILED", Relay: core.RelayResult{
			Verdict: core.VerdictFailed,
			Err:     errors.New("超时"),
		}},
		"NOTAPPLICABLE": {Node: "NOTAPPLICABLE", Relay: core.RelayResult{Verdict: core.VerdictNotApplicable}},
		"NEEDSCORE":     {Node: "NEEDSCORE", Relay: core.RelayResult{Verdict: core.VerdictNeedsCore}},
		"UNSUPPORTED":   {Node: "UNSUPPORTED", Relay: core.RelayResult{Verdict: core.VerdictUnsupported}},
	}
	visible := []int{0, 1, 2, 3, 4, 5, 6, 7}

	got := orderIndices(nodes, visible, orderRelay, measurements)
	// Measured nodes ascending (SLOW before TIE: same number, subscription order
	// decides), then the ones with no usable number in subscription order.
	if want := []int{1, 4, 7, 0, 2, 3, 5, 6}; !reflect.DeepEqual(got, want) {
		t.Errorf("应当把未测/不适用/失败排在最后并保持原顺序 %v，实际 %v", want, got)
	}
}

func TestOrderIndicesOnlyTouchesTheVisibleRows(t *testing.T) {
	nodes := relayNodes()

	// A search shows JP-01 and JP-02; the ordering has to arrange those two, not
	// resurrect the rows the filter hid.
	got := orderIndices(nodes, []int{1, 3}, orderRelay, relayResults())
	if want := []int{3, 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("过滤结果内应当按延迟升序 %v，实际 %v", want, got)
	}
}

func TestOOrdersTheListByRelayLatency(t *testing.T) {
	session := &fakeSession{nodes: relayNodes(), results: relayResults()}
	m := newTestModel(t, session, false)
	pressSweep(t, m)
	assertListOrder(t, m, "HK-01", "JP-01", "SG-01", "JP-02")

	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")})

	assertListOrder(t, m, "JP-02", "SG-01", "JP-01", "HK-01")
	assertStatus(t, m, "按经节点延迟升序")
	if view := stripANSI(m.View()); !strings.Contains(view, "o 排序") {
		t.Error("帮助行应当说明 o 会切换顺序")
	}
}

func TestOAgainRestoresTheSubscriptionOrder(t *testing.T) {
	session := &fakeSession{nodes: relayNodes(), results: relayResults()}
	m := newTestModel(t, session, false)
	pressSweep(t, m)

	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")})
	assertListOrder(t, m, "JP-02", "SG-01", "JP-01", "HK-01")

	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")})
	assertListOrder(t, m, "HK-01", "JP-01", "SG-01", "JP-02")
	assertStatus(t, m, "订阅原顺序")
}

func TestTheCursorFollowsItsNodeAcrossOrderChanges(t *testing.T) {
	session := &fakeSession{nodes: relayNodes(), results: relayResults()}
	m := newTestModel(t, session, false)
	pressSweep(t, m)
	m.cursor = 1 // JP-01
	if got := cursorNodeName(t, m); got != "JP-01" {
		t.Fatalf("光标应当在 JP-01 上，实际 %s", got)
	}

	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")})
	assertListOrder(t, m, "JP-02", "SG-01", "JP-01", "HK-01")
	if got := cursorNodeName(t, m); got != "JP-01" {
		t.Errorf("排序后光标应当仍在 JP-01 上，实际 %s", got)
	}

	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")})
	if got := cursorNodeName(t, m); got != "JP-01" {
		t.Errorf("切回订阅顺序后光标应当仍在 JP-01 上，实际 %s", got)
	}
}

func TestTheCursorFollowsItsNodeThroughTheFilter(t *testing.T) {
	session := &fakeSession{nodes: relayNodes(), results: relayResults()}
	m := newTestModel(t, session, false)
	pressSweep(t, m)
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")})
	assertListOrder(t, m, "JP-02", "SG-01", "JP-01", "HK-01")

	m.cursor = 2 // JP-01 in the relay order
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("jp")})

	// The filter keeps the cursor's node, so the ordering has to arrange the two
	// matches and the cursor has to land back on JP-01 inside them.
	assertListOrder(t, m, "JP-02", "JP-01")
	if got := cursorNodeName(t, m); got != "JP-01" {
		t.Errorf("过滤后光标应当仍在 JP-01 上，实际 %s", got)
	}

	// Clearing the search keeps both the order and the node.
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	assertListOrder(t, m, "JP-02", "SG-01", "JP-01", "HK-01")
	if got := cursorNodeName(t, m); got != "JP-01" {
		t.Errorf("清除搜索后光标应当仍在 JP-01 上，实际 %s", got)
	}
}

func TestABatchDoesNotReorderTheRowsUntilItFinishes(t *testing.T) {
	session := &fakeSession{nodes: relayNodes(), results: relayResults()}
	m := newTestModel(t, session, false)
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")})
	// Nothing measured yet: every node ties, so the rows are still in subscription
	// order even though the relay order is the chosen one.
	assertListOrder(t, m, "HK-01", "JP-01", "SG-01", "JP-02")

	cmd := startSweep(t, m)
	first, cmd := stepResult(t, m, cmd)
	if first.Node != "HK-01" {
		t.Fatalf("批量测试应当按可见顺序测，第一条应当是 HK-01，实际 %s", first.Node)
	}
	if !strings.Contains(stripANSI(m.renderList()), "300ms") {
		t.Fatalf("第一条结果应当已经落到列表里:\n%s", stripANSI(m.renderList()))
	}
	// The row that would rank last has just been measured, yet the list holds still
	// while the rest of the batch is still landing.
	assertListOrder(t, m, "HK-01", "JP-01", "SG-01", "JP-02")

	// A second result is enough to change the ranking — 200ms beats 300ms — so a
	// model that re-sorted on every result would move JP-01 above HK-01 here.
	second, cmd := stepResult(t, m, cmd)
	if second.Node != "JP-01" {
		t.Fatalf("第二条应当是 JP-01，实际 %s", second.Node)
	}
	assertListOrder(t, m, "HK-01", "JP-01", "SG-01", "JP-02")

	for cmd != nil {
		_, cmd = step(t, m, cmd)
	}
	assertListOrder(t, m, "JP-02", "SG-01", "JP-01", "HK-01")
}

func TestTheCursorFollowsItsNodeWhenABatchFinishes(t *testing.T) {
	session := &fakeSession{nodes: relayNodes(), results: relayResults()}
	m := newTestModel(t, session, false)
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")})
	m.cursor = 2 // SG-01
	if got := cursorNodeName(t, m); got != "SG-01" {
		t.Fatalf("光标应当在 SG-01 上，实际 %s", got)
	}

	cmd := startSweep(t, m)
	if _, cmd = step(t, m, cmd); cmd == nil {
		t.Fatal("批量测试还没结束")
	}
	if got := cursorNodeName(t, m); got != "SG-01" {
		t.Errorf("批量测试进行中光标不应移动，实际 %s", got)
	}

	for cmd != nil {
		_, cmd = step(t, m, cmd)
	}
	// The batch's numbers have now been applied, which moves SG-01 up a row.
	assertListOrder(t, m, "JP-02", "SG-01", "JP-01", "HK-01")
	if got := cursorNodeName(t, m); got != "SG-01" {
		t.Errorf("批量测试结束后光标应当仍在 SG-01 上，实际 %s", got)
	}
}

func TestWideTerminalShowsBothNumericColumns(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)
	m.width = 120
	pressMeasure(t, m)

	header := columnHeader(t, m)
	if !strings.Contains(header, "握手") {
		t.Errorf("宽终端应当有握手列标题，实际 %q", header)
	}
	if !strings.HasSuffix(header, "经节点") {
		t.Errorf("经节点标题应当右对齐到最后一列，实际 %q", header)
	}
	if width := runewidth.StringWidth(header); width != m.width {
		t.Errorf("列标题应当右对齐到第 %d 列，实际 %d", m.width, width)
	}
	if handshake, relay := numericCells(t, rowLine(t, m.View(), "HK-01")); handshake != "12ms" || relay != "245ms" {
		t.Errorf("宽终端应当同时画出两列，实际 %q / %q", handshake, relay)
	}
}

func TestNarrowTerminalKeepsOnlyTheRelayColumn(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)
	m.width = 80
	pressMeasure(t, m)

	header := columnHeader(t, m)
	if strings.Contains(header, "握手") {
		t.Errorf("窄终端不应再画握手列标题，实际 %q", header)
	}
	if !strings.HasSuffix(header, "经节点") {
		t.Errorf("窄终端应当只保留经节点标题，实际 %q", header)
	}
	if width := runewidth.StringWidth(header); width != m.width {
		t.Errorf("列标题应当右对齐到第 %d 列，实际 %d", m.width, width)
	}

	row := rowLine(t, m.View(), "HK-01")
	if relay := relayCell(t, row); relay != "245ms" {
		t.Errorf("窄终端仍然要画经节点数字，实际 %q", relay)
	}
	if strings.Contains(row, "12ms") {
		t.Errorf("窄终端的行不应再画握手数字: %q", row)
	}
}

func TestNodeNameKeepsItsWidthInBothLayouts(t *testing.T) {
	nodes := []subscription.Node{
		{Name: strings.Repeat("香", 30), Type: "ss", Server: "203.0.113.10", Port: 8388},
		{Name: "香港 IEPL 01", Type: "vmess", Server: "203.0.113.20", Port: 443},
	}
	m := newTestModel(t, &fakeSession{nodes: nodes}, false)

	for _, width := range []int{120, 80} {
		m.width = width

		row := rowLine(t, m.View(), "香香")
		field := nameFieldWidth(t, m, row)
		if field < minNameWidth {
			t.Errorf("宽度 %d 时节点名只有 %d 格，至少应有 %d 格: %q", width, field, minNameWidth, row)
		}
		// A 60-cell name is the worst case: it has to be cut with an ellipsis
		// rather than pushed off the row, and it has to be cut well past the floor.
		if name := nodes[0].Name; field < runewidth.StringWidth(name) {
			if !strings.Contains(row, "香香…") {
				t.Errorf("宽度 %d 时放不下的节点名应当用省略号截断: %q", width, row)
			}
		} else if !strings.Contains(row, name) {
			t.Errorf("宽度 %d 时节点名应当完整显示，实际 %q", width, row)
		}
		if short := rowLine(t, m.View(), "香港 IEPL 01"); !strings.Contains(short, "香港 IEPL 01") {
			t.Errorf("宽度 %d 时 12 格的节点名应当完整显示，实际 %q", width, short)
		}
	}
}

func TestTheStatusLineKeepsBothReadingsAtEveryWidth(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)
	pressMeasure(t, m)

	for _, width := range []int{120, 80} {
		m.width = width
		view := stripANSI(m.View())
		if !strings.Contains(view, "握手 12ms") || !strings.Contains(view, "经节点 245ms") {
			t.Errorf("宽度 %d 时状态栏仍应给出两个值:\n%s", width, view)
		}
	}
}
