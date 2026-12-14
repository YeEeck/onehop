package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"onehop/internal/core"
)

// startSweep presses T and returns the command that reads the first result.
func startSweep(t *testing.T, m *model) tea.Cmd {
	t.Helper()
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("T")})
	if cmd == nil {
		t.Fatal("T 应当返回一个读取结果的命令")
	}
	return cmd
}

// pressSweep presses T and drains the whole batch, which is what the Bubble Tea
// runtime does with the commands the model keeps re-arming.
func pressSweep(t *testing.T, m *model) {
	t.Helper()
	for cmd := startSweep(t, m); cmd != nil; {
		_, cmd = step(t, m, cmd)
	}
}

// step runs one read command and feeds the message back in, returning the
// model's next read command. Running the commands inline is what the Bubble Tea
// runtime does; nothing here sleeps.
func step(t *testing.T, m *model, cmd tea.Cmd) (tea.Msg, tea.Cmd) {
	t.Helper()
	if cmd == nil {
		t.Fatal("批量测试还在进行时应当继续读取结果")
	}
	msg := cmd()
	_, next := m.Update(msg)
	return msg, next
}

// stepResult reads exactly one measurement out of a running batch.
func stepResult(t *testing.T, m *model, cmd tea.Cmd) (core.Measurement, tea.Cmd) {
	t.Helper()
	msg, next := step(t, m, cmd)
	measured, ok := msg.(measuredMsg)
	if !ok {
		t.Fatalf("应当读到一条测量结果，实际 %T", msg)
	}
	return measured.result, next
}

// assertStatus fails unless the status line says want.
func assertStatus(t *testing.T, m *model, want string) {
	t.Helper()
	if view := stripANSI(m.View()); !strings.Contains(view, want) {
		t.Fatalf("状态栏应当包含 %q，实际:\n%s", want, view)
	}
}

func TestSweepMeasuresOnlyTheVisibleNodes(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)

	// A filter narrows the sweep: T means "measure what I can see", so a search is
	// also a way to leave the rest of the subscription alone. Enter commits the
	// search and leaves the list filtered, which is where T is pressed.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("jp")})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.searching || len(m.visible) != 1 {
		t.Fatalf("过滤后应当只剩一个节点，实际 searching=%v visible=%d", m.searching, len(m.visible))
	}
	pressSweep(t, m)

	if len(session.batches) != 1 {
		t.Fatalf("T 应当发起一次批量测试，实际 %d 次", len(session.batches))
	}
	if names := session.batches[0]; len(names) != 1 || names[0] != "JP-01" {
		t.Fatalf("T 应当只测过滤后的节点，实际 %v", names)
	}

	// The nodes the filter hid were never measured.
	m.searching = false
	m.query = ""
	m.applyFilter()
	for _, name := range []string{"HK-01", "SG-01"} {
		if handshake, relay := numericCells(t, rowLine(t, m.View(), name)); handshake != "—" || relay != "—" {
			t.Errorf("%s 不在可见集合里，不应被测到，实际 %q / %q", name, handshake, relay)
		}
	}

	// Clearing the filter and sweeping again covers the whole list.
	pressSweep(t, m)
	if len(session.batches) != 2 {
		t.Fatalf("应当发起第二次批量测试，实际 %d 次", len(session.batches))
	}
	if names := session.batches[1]; len(names) != len(testNodes()) {
		t.Fatalf("清除过滤后应当测全部 %d 个节点，实际 %v", len(testNodes()), names)
	}
	for _, node := range testNodes() {
		handshake, relay := numericCells(t, rowLine(t, m.View(), node.Name))
		if handshake != "12ms" || relay != "245ms" {
			t.Errorf("%s 应当显示 12ms / 245ms，实际 %q / %q", node.Name, handshake, relay)
		}
	}
}

func TestSweepProgressAdvancesWithEveryResult(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	cmd := startSweep(t, m)

	assertStatus(t, m, "正在测试 0/3")

	first, cmd := stepResult(t, m, cmd)
	assertStatus(t, m, "正在测试 1/3")
	if first.Node == "" {
		t.Fatal("结果必须自带节点名：并发下到达顺序说明不了它属于谁")
	}
	if handshake, relay := numericCells(t, rowLine(t, m.View(), first.Node)); handshake != "12ms" || relay != "245ms" {
		t.Errorf("%s 应当已经填上数字，实际 %q / %q", first.Node, handshake, relay)
	}
	for _, node := range testNodes() {
		if node.Name == first.Node {
			continue
		}
		if handshake, _ := numericCells(t, rowLine(t, m.View(), node.Name)); handshake != "…" {
			t.Errorf("%s 还没测完，握手列应当是 …，实际 %q", node.Name, handshake)
		}
	}

	_, cmd = stepResult(t, m, cmd)
	assertStatus(t, m, "正在测试 2/3")
	_, cmd = stepResult(t, m, cmd)
	assertStatus(t, m, "正在测试 3/3")

	if _, next := step(t, m, cmd); next != nil {
		t.Error("批量测试结束之后不应再有读取命令")
	}
	assertStatus(t, m, "测试完成 3/3")
	if len(m.measuring) != 0 {
		t.Errorf("测试结束后不应还有进行中标记，实际 %v", m.measuring)
	}
	if m.batch != nil {
		t.Error("测试结束后不应还有批量测试")
	}
}

// TestTheStatusLineFollowsTheCursorAfterASweep pins the status line's promise: it
// carries the cursor node's two readings at every width, not only after a one-node
// t, and moving the cursor is enough to change them.
func TestTheStatusLineFollowsTheCursorAfterASweep(t *testing.T) {
	session := &fakeSession{nodes: testNodes(), results: map[string]core.Measurement{
		"HK-01": measured("HK-01", 245),
		"JP-01": measured("JP-01", 80),
		"SG-01": measured("SG-01", 400),
	}}
	m := newTestModel(t, session, false)
	pressSweep(t, m)

	readings := []string{"经节点 245ms", "经节点 80ms", "经节点 400ms"}
	for _, width := range []int{120, 80} {
		m.width = width
		for index, want := range readings {
			m.cursor = index
			line := statusLine(t, m)
			if !strings.Contains(line, "握手 12ms") || !strings.Contains(line, want) {
				t.Errorf("宽度 %d、光标第 %d 行时状态行应当给出该节点的读数，实际 %q", width, index, line)
			}
		}
	}

	// Sorting is not a reading event, but the rows move under the cursor: the
	// readings stay with the node the cursor is still on, not with the row.
	m.width = 120
	m.cursor = 2 // SG-01, which the relay order moves up
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")})
	if got := cursorNodeName(t, m); got != "SG-01" {
		t.Fatalf("排序后光标应当仍在 SG-01 上，实际 %s", got)
	}
	if line := statusLine(t, m); !strings.Contains(line, "经节点 400ms") {
		t.Errorf("排序后状态行应当仍是光标节点的读数，实际 %q", line)
	}
}

// TestASingleMeasurementKeepsItsReadingsInTheSegment pins what the one-shot case
// is: the message says what just happened, and the numbers live in the readings
// segment instead of being repeated (or suffixed with the node name) in the
// message.
func TestASingleMeasurementKeepsItsReadingsInTheSegment(t *testing.T) {
	m := newTestModel(t, &fakeSession{nodes: testNodes()}, false)
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	if cmd == nil {
		t.Fatal("t 应当返回一个读取结果的命令")
	}
	for cmd != nil {
		_, cmd = step(t, m, cmd)
	}

	line := statusLine(t, m)
	if !strings.Contains(line, "已测完 HK-01") {
		t.Errorf("测完一个节点应当说明测完了哪个，实际 %q", line)
	}
	if !strings.HasSuffix(line, "握手 12ms · 经节点 245ms") {
		t.Errorf("状态行应当以光标节点的读数结尾，实际 %q", line)
	}
	if count := strings.Count(line, "12ms"); count != 1 {
		t.Errorf("读数只应出现一次，实际 %d 次: %q", count, line)
	}
}

func TestEscCancelsTheSweepAndKeepsWhatWasMeasured(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	cmd := startSweep(t, m)
	first, pending := stepResult(t, m, cmd)

	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	if m.batch != nil {
		t.Fatal("Esc 之后不应还有进行中的批量测试")
	}
	if session.batchCtx.Err() == nil {
		t.Fatal("Esc 应当取消批量测试的 context")
	}
	assertStatus(t, m, "已取消测试（已测 1/3）")

	// The numbers that already arrived stay exactly where they were.
	handshake, relay := numericCells(t, rowLine(t, m.View(), first.Node))
	if handshake != "12ms" || relay != "245ms" {
		t.Errorf("取消不应清掉已测出的数字，实际 %q / %q", handshake, relay)
	}
	for _, node := range testNodes() {
		if m.measuring[node.Name] {
			t.Errorf("%s 不应还标着 …", node.Name)
		}
		if node.Name == first.Node {
			continue
		}
		if handshake, _ := numericCells(t, rowLine(t, m.View(), node.Name)); handshake != "—" {
			t.Errorf("%s 没有被测到，应当仍是 —，实际 %q", node.Name, handshake)
		}
	}

	// A result that was already on its way when Esc landed is not the screen's
	// business any more.
	msg := pending()
	if measured, ok := msg.(measuredMsg); ok {
		m.Update(measured)
		if handshake, _ := numericCells(t, rowLine(t, m.View(), measured.result.Node)); handshake != "—" {
			t.Errorf("取消之后到达的结果不应写进列表，%s 实际 %q", measured.result.Node, handshake)
		}
	}

	// With nothing running, Esc is still the no-op it has always been.
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc}); cmd != nil {
		t.Error("没有批量测试时 Esc 不应产生命令")
	}
}

func TestEscWhileSearchingClearsTheSearchOnly(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	startSweep(t, m)

	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	if !m.searching {
		t.Fatal("批量测试期间仍应能进入搜索")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.searching {
		t.Fatal("搜索态的 Esc 应当退出搜索")
	}
	if m.batch == nil {
		t.Fatal("搜索态的 Esc 只清搜索，不应取消批量测试")
	}
	if session.batchCtx.Err() != nil {
		t.Fatal("搜索态的 Esc 不应取消批量测试")
	}
}

func TestPressingSweepAgainRestartsIt(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	cmd := startSweep(t, m)
	firstCtx := session.batchCtx

	// Hold one result of the first batch without delivering it yet.
	straggler := cmd()

	cmd = startSweep(t, m)
	if firstCtx.Err() == nil {
		t.Fatal("重按 T 应当先取消上一批")
	}
	if len(session.batches) != 2 {
		t.Fatalf("应当发起两次批量测试，实际 %d 次", len(session.batches))
	}
	if session.batchCtx == firstCtx {
		t.Fatal("第二批应当有自己的 context")
	}
	assertStatus(t, m, "正在测试 0/3")

	// The cancelled batch's straggler must not write over the new batch.
	m.Update(straggler)
	assertStatus(t, m, "正在测试 0/3")
	if m.batch == nil || m.batch.done != 0 {
		t.Fatalf("旧批次的结果不应计入新批次，实际 %+v", m.batch)
	}

	_, cmd = stepResult(t, m, cmd)
	assertStatus(t, m, "正在测试 1/3")
}

func TestMeasuringOneNodeCancelsTheSweep(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	m.cursor = 1 // JP-01
	startSweep(t, m)
	firstCtx := session.batchCtx

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	if cmd == nil {
		t.Fatal("t 应当返回一个读取结果的命令")
	}
	if firstCtx.Err() == nil {
		t.Fatal("批量测试中按 t 应当先取消它")
	}
	if len(session.batches) != 2 || len(session.batches[1]) != 1 || session.batches[1][0] != "JP-01" {
		t.Fatalf("t 应当只测光标节点，实际 %v", session.batches)
	}
	assertStatus(t, m, "正在测延迟 → JP-01")
}

func TestStoppingTheCoreCancelsTheSweepAndDimsRelays(t *testing.T) {
	session := &fakeSession{nodes: testNodes(), running: true, selected: "HK-01", addr: "127.0.0.1:7890"}
	m := newTestModel(t, session, false)

	// A live reading first, then a sweep that is still running when the core goes.
	measured := pressMeasure(t, m)
	startSweep(t, m)
	firstCtx := session.batchCtx

	_, stopCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	if stopCmd == nil {
		t.Fatal("s 应当返回停止命令")
	}
	m.Update(stopCmd())

	if firstCtx.Err() == nil {
		t.Fatal("停止内核应当取消进行中的批量测试")
	}
	if m.batch != nil {
		t.Fatal("停止内核后不应还有批量测试在跑")
	}
	assertStatus(t, m, "经节点结果已失效")

	handshake, relay := numericCells(t, rowLine(t, m.View(), measured.Node))
	if handshake != "12ms" {
		t.Errorf("握手不依赖内核，停止后应当保留，实际 %q", handshake)
	}
	if relay != "245ms" {
		t.Errorf("失效的经节点数字应当留在原地，实际 %q", relay)
	}

	stored := m.measurements[measured.Node].Relay
	if !m.invalidatedRelay[measured.Node] {
		t.Fatal("停止内核后经节点结果应当标记为失效")
	}
	// 失效 is drawn faint rather than in the latency colour: the digits are still
	// there, but they no longer describe the core that runs now.
	if !relayReading(true, stored).style.GetFaint() {
		t.Error("失效的经节点数字应当变暗")
	}
	if fresh := relayReading(false, stored).style; fresh.GetFaint() {
		t.Error("没有失效的数字不应变暗")
	} else if want := bandStyle(relayBand(stored.Latency)).GetForeground(); fresh.GetForeground() != want {
		t.Errorf("没有失效的数字应当按延迟着色 %v，实际 %v", want, fresh.GetForeground())
	}
}

func TestStartingOrRestartingACoreForgetsRelaysButKeepsHandshakes(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	pressMeasure(t, m)
	if handshake, relay := numericCells(t, rowLine(t, m.View(), "HK-01")); handshake != "12ms" || relay != "245ms" {
		t.Fatalf("测完应当有数字，实际 %q / %q", handshake, relay)
	}

	// A start is a new core, and a new core has measured nothing through any node.
	_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if startCmd == nil {
		t.Fatal("Enter 应当返回启动命令")
	}
	m.Update(startCmd())

	handshake, relay := numericCells(t, rowLine(t, m.View(), "HK-01"))
	if handshake != "12ms" {
		t.Errorf("握手不依赖内核，启动后应当保留，实际 %q", handshake)
	}
	if relay != "—" {
		t.Errorf("新内核没有任何经节点结果，启动后应当是 —，实际 %q", relay)
	}
	if stored := m.measurements["HK-01"].Relay.Verdict; stored != core.VerdictUnmeasured {
		t.Errorf("经节点结果应当被清掉，实际 %v", stored)
	}

	// A restart replaces the core, so the same rule applies.
	pressMeasure(t, m)
	if _, relay := numericCells(t, rowLine(t, m.View(), "HK-01")); relay != "245ms" {
		t.Fatalf("重测后应当又有数字，实际 %q", relay)
	}
	_, restartCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	if restartCmd == nil {
		t.Fatal("r 应当返回重启命令")
	}
	m.Update(restartCmd())

	handshake, relay = numericCells(t, rowLine(t, m.View(), "HK-01"))
	if handshake != "12ms" || relay != "—" {
		t.Errorf("重启后应当只保留握手数字，实际 %q / %q", handshake, relay)
	}
}

func TestQuittingDoesNotWaitForTheSweep(t *testing.T) {
	t.Run("内核未运行", func(t *testing.T) {
		session := &fakeSession{nodes: testNodes()}
		m := newTestModel(t, session, false)
		startSweep(t, m)
		batchCtx := session.batchCtx

		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
		if cmd == nil {
			t.Fatal("q 应当退出")
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Fatal("q 应当直接退出，不等测量结果")
		}
		if batchCtx.Err() == nil {
			t.Fatal("退出时应当取消批量测试")
		}
	})

	t.Run("内核运行中", func(t *testing.T) {
		session := &fakeSession{nodes: testNodes(), running: true, selected: "HK-01", addr: "127.0.0.1:7890"}
		m := newTestModel(t, session, false)
		startSweep(t, m)
		batchCtx := session.batchCtx

		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
		if cmd == nil {
			t.Fatal("q 应当先停内核再退出")
		}
		if _, ok := cmd().(quitMsg); !ok {
			t.Fatal("应当返回 quitMsg")
		}
		if batchCtx.Err() == nil {
			t.Fatal("退出时应当取消批量测试")
		}
	})
}

func TestSweepKeepsTheListInteractive(t *testing.T) {
	session := &fakeSession{nodes: testNodes(), running: true, selected: "HK-01", addr: "127.0.0.1:7890"}
	m := newTestModel(t, session, false)
	cmd := startSweep(t, m)
	batchCtx := session.batchCtx
	if m.busy {
		t.Fatal("批量测试不应把界面标记为忙碌")
	}

	// Arrows still move the cursor.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.cursor != 1 {
		t.Fatalf("批量测试中方向键应当照常移动，实际 cursor = %d", m.cursor)
	}

	// Search still filters, and Esc still leaves it.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("trojan")})
	if !m.searching || len(m.visible) != 1 || m.nodes[m.visible[0]].Name != "SG-01" {
		t.Fatalf("批量测试中仍应能搜索，实际 searching=%v visible=%d", m.searching, len(m.visible))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Esc clears the search and leaves the cursor on SG-01, the node it followed
	// through the filter. Switching the selected node is not a measurement event:
	// the batch carries on.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	_, switchCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if switchCmd == nil {
		t.Fatal("批量测试中 Enter 仍应能切换节点")
	}
	if _, ok := switchCmd().(switchedMsg); !ok {
		t.Fatal("Enter 应当切换节点")
	}
	if len(session.switched) != 1 || session.switched[0] != "SG-01" {
		t.Fatalf("应当切换到 SG-01，实际 %v", session.switched)
	}
	if m.batch == nil || batchCtx.Err() != nil {
		t.Fatal("切换节点不应打扰进行中的批量测试")
	}

	_, cmd = stepResult(t, m, cmd)
	assertStatus(t, m, "正在测试 1/3")
}

func TestSweepWithoutVisibleNodesExplainsItself(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	m.query = "nothing-matches"
	m.applyFilter()

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("T")})
	if cmd != nil {
		t.Fatal("没有可见节点时不应发起批量测试")
	}
	if len(session.batches) != 0 {
		t.Fatalf("不应调用会话，实际 %v", session.batches)
	}
	assertStatus(t, m, "没有可测的节点")
}

// TestSweepKeysDoNotTouchTheCursor pins one promise of the feature: measuring is
// never a selection.
func TestSweepKeysDoNotTouchTheCursor(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	m.cursor = 2

	pressSweep(t, m)
	if m.cursor != 2 {
		t.Fatalf("批量测试不应移动光标，实际 %d", m.cursor)
	}
	if session.Running() {
		t.Fatal("批量测试不应启动内核")
	}
	if len(session.started) != 0 {
		t.Fatalf("批量测试不应启动内核，实际 %v", session.started)
	}
}
