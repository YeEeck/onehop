package tui

import (
	"errors"
	"math"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"onehop/internal/core"
)

// trafficLine is the rendered line between the three header lines and the node
// list: the gap the 实时流量 reading takes over.
func trafficLine(t *testing.T, m *model) string {
	t.Helper()
	lines := strings.Split(stripANSI(m.View()), "\n")
	if len(lines) < 4 {
		t.Fatalf("view 太短，没有流量行:\n%s", stripANSI(m.View()))
	}
	return lines[3]
}

// startCore presses Enter, delivers the start result and returns the command
// that reads the first 实时流量 update.
func startCore(t *testing.T, m *model) tea.Cmd {
	t.Helper()
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("Enter 应当返回启动命令")
	}
	msg := cmd()
	if started, ok := msg.(startedMsg); !ok || started.err != nil {
		t.Fatalf("启动消息异常: %#v", msg)
	}
	_, read := m.Update(msg)
	if read == nil {
		t.Fatal("启动成功后应当开始观察实时流量")
	}
	return read
}

// feedTraffic sends one update on the latest observation's stream and delivers
// it to the model, returning the command that reads the next one.
func feedTraffic(t *testing.T, m *model, session *fakeSession, read tea.Cmd, update core.TrafficUpdate) tea.Cmd {
	t.Helper()
	stream := session.trafficStreams[len(session.trafficStreams)-1]
	stream <- update
	msg := read()
	if _, ok := msg.(trafficMsg); !ok {
		t.Fatalf("应当读到一条流量更新，实际 %T", msg)
	}
	_, next := m.Update(msg)
	return next
}

func liveTrafficSample() core.TrafficSample {
	return core.TrafficSample{
		UpRate: 1536, DownRate: 2 * 1024 * 1024,
		UpTotal:   core.TrafficTotal{Bytes: 3 * 1024 * 1024, Reported: true},
		DownTotal: core.TrafficTotal{Bytes: 4 * 1024 * 1024 * 1024, Reported: true},
	}
}

func TestTrafficLineAppearsWithTheCoreAndDisappearsWhenItStops(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("内核未运行时不应有流量行，实际 %q", line)
	}

	read := startCore(t, m)
	if len(session.trafficCtxs) != 1 {
		t.Fatalf("内核启动成功后应当开始观察，实际 %d 次", len(session.trafficCtxs))
	}
	read = feedTraffic(t, m, session, read, core.TrafficUpdate{
		State:  core.TrafficLive,
		Sample: liveTrafficSample(),
	})
	want := "流量  ↑ 1.5 KiB/s  ↓ 2.0 MiB/s  ·  累计 ↑ 3.0 MiB  ↓ 4.0 GiB"
	if line := trafficLine(t, m); line != want {
		t.Fatalf("实时流量行 = %q, want %q", line, want)
	}

	// s stops the core; the reading goes away with it.
	_, stopCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	if stopCmd == nil {
		t.Fatal("s 应当返回停止命令")
	}
	m.Update(stopCmd())
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("停止内核后流量行应当消失，实际 %q", line)
	}
	if session.trafficCtxs[0].Err() == nil {
		t.Fatal("停止内核应当取消实时流量观察")
	}

	// A reading already on its way from the old observation must not bring the
	// line back after it was cleared.
	session.trafficStreams[0] <- core.TrafficUpdate{State: core.TrafficLive, Sample: liveTrafficSample()}
	old := read()
	if _, ok := old.(trafficMsg); !ok {
		t.Fatalf("旧观察应当留下一条迟到消息，实际 %T", old)
	}
	m.Update(old)
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("停止后的迟到更新不应恢复流量行，实际 %q", line)
	}
}

func TestTrafficLineShowsEveryState(t *testing.T) {
	cases := []struct {
		name   string
		update core.TrafficUpdate
		want   string
	}{
		{
			"等待首样本",
			core.TrafficUpdate{State: core.TrafficWaiting},
			"流量  ↑ —  ↓ —",
		},
		{
			"不可用",
			core.TrafficUpdate{State: core.TrafficUnavailable},
			"流量  不可用",
		},
		{
			"不支持",
			core.TrafficUpdate{State: core.TrafficUnsupported},
			"流量  不支持",
		},
		{
			"实时",
			core.TrafficUpdate{State: core.TrafficLive, Sample: liveTrafficSample()},
			"流量  ↑ 1.5 KiB/s  ↓ 2.0 MiB/s  ·  累计 ↑ 3.0 MiB  ↓ 4.0 GiB",
		},
		{
			"采样中断",
			core.TrafficUpdate{State: core.TrafficInterrupted, Sample: liveTrafficSample()},
			"流量  ↑ 1.5 KiB/s  ↓ 2.0 MiB/s  ·  累计 ↑ 3.0 MiB  ↓ 4.0 GiB · 采样中断",
		},
		{
			"累计字段缺失",
			core.TrafficUpdate{
				State:  core.TrafficLive,
				Sample: core.TrafficSample{UpRate: 1024, DownRate: 512},
			},
			"流量  ↑ 1.0 KiB/s  ↓ 512 B/s  ·  累计 ↑ —  ↓ —",
		},
		{
			"只有一个累计字段",
			core.TrafficUpdate{
				State: core.TrafficLive,
				Sample: core.TrafficSample{
					UpRate: 1024, DownRate: 512,
					UpTotal: core.TrafficTotal{Reported: true},
				},
			},
			"流量  ↑ 1.0 KiB/s  ↓ 512 B/s  ·  累计 ↑ 0 B  ↓ —",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			session := &fakeSession{nodes: testNodes()}
			m := newTestModel(t, session, false)
			read := startCore(t, m)
			feedTraffic(t, m, session, read, tc.update)
			if line := trafficLine(t, m); line != tc.want {
				t.Fatalf("流量行 = %q, want %q", line, tc.want)
			}
		})
	}
}

func TestUnsupportedTrafficNeverPassesThroughWaiting(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	read := startCore(t, m)

	// The TUI does not know the backend's capabilities, so it must not invent a
	// 等待 state before the session's first update says what is happening.
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("首条状态到来前不应先显示等待，实际 %q", line)
	}
	feedTraffic(t, m, session, read, core.TrafficUpdate{State: core.TrafficUnsupported})
	if line := trafficLine(t, m); line != "流量  不支持" {
		t.Fatalf("不支持的后端应当显示 不支持，实际 %q", line)
	}
}

func TestTrafficLineStaysAfterTheObservationStreamCloses(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	read := startCore(t, m)
	read = feedTraffic(t, m, session, read, core.TrafficUpdate{State: core.TrafficUnavailable})

	close(session.trafficStreams[0])
	msg := read()
	if _, ok := msg.(trafficDoneMsg); !ok {
		t.Fatalf("流关闭后应当得到 trafficDoneMsg，实际 %T", msg)
	}
	_, next := m.Update(msg)
	if next != nil {
		t.Fatal("观察流关闭后不应继续读取")
	}
	if line := trafficLine(t, m); line != "流量  不可用" {
		t.Fatalf("流结束后最后一次状态应当留在屏幕上，实际 %q", line)
	}
	if session.trafficCtxs[0].Err() == nil {
		t.Fatal("观察流关闭后应当释放观察的 context")
	}
}

func TestTrafficLineClearsAStalledStateWhenANewSampleArrives(t *testing.T) {
	cases := []struct {
		name    string
		stalled core.TrafficUpdate
		want    string
	}{
		{
			"采样中断",
			core.TrafficUpdate{State: core.TrafficInterrupted, Sample: liveTrafficSample()},
			"流量  ↑ 1.5 KiB/s  ↓ 2.0 MiB/s  ·  累计 ↑ 3.0 MiB  ↓ 4.0 GiB · 采样中断",
		},
		{
			"不可用",
			core.TrafficUpdate{State: core.TrafficUnavailable},
			"流量  不可用",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			session := &fakeSession{nodes: testNodes()}
			m := newTestModel(t, session, false)
			read := startCore(t, m)
			read = feedTraffic(t, m, session, read, tc.stalled)
			if line := trafficLine(t, m); line != tc.want {
				t.Fatalf("重连前的流量行 = %q, want %q", line, tc.want)
			}

			// The session hands over the new sample on the same observation. No
			// key is pressed: the stalled state and its mark simply disappear.
			feedTraffic(t, m, session, read, core.TrafficUpdate{
				State:  core.TrafficLive,
				Sample: liveTrafficSample(),
			})
			const live = "流量  ↑ 1.5 KiB/s  ↓ 2.0 MiB/s  ·  累计 ↑ 3.0 MiB  ↓ 4.0 GiB"
			if line := trafficLine(t, m); line != live {
				t.Fatalf("恢复后的流量行 = %q, want %q", line, live)
			}
			if session.trafficCtxs[0].Err() != nil {
				t.Fatal("恢复样本到来后仍应继续观察")
			}
		})
	}
}

func TestTrafficFormattingUnits(t *testing.T) {
	rateCases := []struct {
		bytes uint64
		want  string
	}{
		{0, "0 B/s"},
		{1, "1 B/s"},
		{1023, "1023 B/s"},
		{1024, "1.0 KiB/s"},
		{1536, "1.5 KiB/s"},
		{1024*1024 - 1, "1.0 MiB/s"},
		{1024 * 1024, "1.0 MiB/s"},
		{1024*1024*1024 - 1, "1.0 GiB/s"},
		{1024 * 1024 * 1024, "1.0 GiB/s"},
		{1024*1024*1024*1024 - 1, "1.0 TiB/s"},
		{1024 * 1024 * 1024 * 1024, "1.0 TiB/s"},
		{1024*1024*1024*1024*1024 - 1, "1.0 PiB/s"},
		{1024 * 1024 * 1024 * 1024 * 1024, "1.0 PiB/s"},
		{1024*1024*1024*1024*1024*1024 - 1, "1.0 EiB/s"},
		{1024 * 1024 * 1024 * 1024 * 1024 * 1024, "1.0 EiB/s"},
		{math.MaxUint64, "16.0 EiB/s"},
	}
	for _, tc := range rateCases {
		if got := formatTrafficValue(tc.bytes, trafficRate); got != tc.want {
			t.Errorf("流量速率(%d) = %q, want %q", tc.bytes, got, tc.want)
		}
	}

	totalCases := []struct {
		bytes uint64
		want  string
	}{
		{0, "0 B"},
		{1, "1 B"},
		{1023, "1023 B"},
		{1024, "1.0 KiB"},
		{1536, "1.5 KiB"},
		{1024*1024 - 1, "1.0 MiB"},
		{1024 * 1024, "1.0 MiB"},
		{1024*1024*1024 - 1, "1.0 GiB"},
		{1024 * 1024 * 1024, "1.0 GiB"},
		{1024*1024*1024*1024 - 1, "1.0 TiB"},
		{1024 * 1024 * 1024 * 1024, "1.0 TiB"},
		{1024*1024*1024*1024*1024 - 1, "1.0 PiB"},
		{1024 * 1024 * 1024 * 1024 * 1024, "1.0 PiB"},
		{1024*1024*1024*1024*1024*1024 - 1, "1.0 EiB"},
		{1024 * 1024 * 1024 * 1024 * 1024 * 1024, "1.0 EiB"},
		{math.MaxUint64, "16.0 EiB"},
	}
	for _, tc := range totalCases {
		if got := formatTrafficValue(tc.bytes, trafficTotal); got != tc.want {
			t.Errorf("累计流量(%d) = %q, want %q", tc.bytes, got, tc.want)
		}
	}
}

func TestTrafficLineFitsTheWidthByDroppingTheTotalsFirst(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	sample := core.TrafficSample{
		UpRate: 1024, DownRate: 2048,
		UpTotal:   core.TrafficTotal{Bytes: 3072, Reported: true},
		DownTotal: core.TrafficTotal{Bytes: 4096, Reported: true},
	}
	read := startCore(t, m)
	feedTraffic(t, m, session, read, core.TrafficUpdate{State: core.TrafficLive, Sample: sample})

	const full = "流量  ↑ 1.0 KiB/s  ↓ 2.0 KiB/s  ·  累计 ↑ 3.0 KiB  ↓ 4.0 KiB"
	const rates = "流量  ↑ 1.0 KiB/s  ↓ 2.0 KiB/s"

	m.width = 80
	if line := trafficLine(t, m); line != full {
		t.Fatalf("宽终端应当显示完整行，实际 %q", line)
	}
	m.width = 50
	if line := trafficLine(t, m); line != rates {
		t.Fatalf("放不下累计时应只保留两个速率，实际 %q", line)
	}
	m.width = 20
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("速率也放不下时应收起整行，实际 %q", line)
	}
	// Resizing wide again decides immediately, without any new update.
	m.width = 80
	if line := trafficLine(t, m); line != full {
		t.Fatalf("重新放宽后应当立刻恢复完整行，实际 %q", line)
	}
}

func TestTrafficInterruptionFallsBackToTheMarkBeforeHiding(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	sample := core.TrafficSample{
		UpRate: 1024, DownRate: 2048,
		UpTotal:   core.TrafficTotal{Bytes: 3072, Reported: true},
		DownTotal: core.TrafficTotal{Bytes: 4096, Reported: true},
	}
	read := startCore(t, m)
	feedTraffic(t, m, session, read, core.TrafficUpdate{State: core.TrafficInterrupted, Sample: sample})

	const ratesWithMark = "流量  ↑ 1.0 KiB/s  ↓ 2.0 KiB/s · 采样中断"
	m.width = 80
	if line := trafficLine(t, m); line != "流量  ↑ 1.0 KiB/s  ↓ 2.0 KiB/s  ·  累计 ↑ 3.0 KiB  ↓ 4.0 KiB · 采样中断" {
		t.Fatalf("宽终端应当保留完整读数并标为采样中断，实际 %q", line)
	}
	m.width = 50
	if line := trafficLine(t, m); line != ratesWithMark {
		t.Fatalf("放不下累计时应只保留速率与采样中断标记，实际 %q", line)
	}
	m.width = 20
	if line := trafficLine(t, m); line != "流量  采样中断" {
		t.Fatalf("只放得下标记时应显示 流量  采样中断，实际 %q", line)
	}
	m.width = 10
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("连标记都放不下时应收起整行，实际 %q", line)
	}
}

func TestTrafficShortStatesHideWhenTooNarrow(t *testing.T) {
	cases := []struct {
		state core.TrafficState
		line  string
		width int
	}{
		{core.TrafficWaiting, "流量  ↑ —  ↓ —", 14},
		{core.TrafficUnsupported, "流量  不支持", 12},
	}
	for _, tc := range cases {
		session := &fakeSession{nodes: testNodes()}
		m := newTestModel(t, session, false)
		read := startCore(t, m)
		feedTraffic(t, m, session, read, core.TrafficUpdate{State: tc.state})

		m.width = tc.width
		if got := trafficLine(t, m); got != tc.line {
			t.Errorf("%v 恰好放下时应显示 %q，实际 %q", tc.state, tc.line, got)
		}
		m.width = tc.width - 1
		if got := trafficLine(t, m); got != "" {
			t.Errorf("%v 放不下时应收起，实际 %q", tc.state, got)
		}
	}
}

func TestTrafficLineIsDimmedOnlyForUncertainStates(t *testing.T) {
	live := core.TrafficUpdate{State: core.TrafficLive, Sample: liveTrafficSample()}
	if text, style := trafficText(live, 100); text == "" || style.GetFaint() {
		t.Errorf("实时流量行应当清晰可见，实际 text=%q faint=%v", text, style.GetFaint())
	}

	interrupted := core.TrafficUpdate{State: core.TrafficInterrupted, Sample: liveTrafficSample()}
	if text, style := trafficText(interrupted, 100); text == "" || !style.GetFaint() {
		t.Errorf("采样中断应当整行变暗，实际 text=%q faint=%v", text, style.GetFaint())
	}

	for _, update := range []core.TrafficUpdate{
		{State: core.TrafficWaiting},
		{State: core.TrafficUnavailable},
		{State: core.TrafficUnsupported},
	} {
		if text, style := trafficText(update, 100); text == "" || !style.GetFaint() {
			t.Errorf("%v 应当使用次要文字样式，实际 text=%q faint=%v", update.State, text, style.GetFaint())
		}
	}
}

func TestTrafficLineTakesTheGapWithoutMovingTheRestOfTheScreen(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	read := startCore(t, m)

	beforeView := stripANSI(m.View())
	beforeLines := strings.Split(beforeView, "\n")
	if len(beforeLines) < 3 {
		t.Fatalf("view 太短:\n%s", beforeView)
	}
	beforeStatus := beforeLines[len(beforeLines)-2]
	beforeHelp := beforeLines[len(beforeLines)-1]
	beforeList := stripANSI(m.renderList())
	beforeHeight := m.listHeight()

	feedTraffic(t, m, session, read, core.TrafficUpdate{
		State:  core.TrafficLive,
		Sample: liveTrafficSample(),
	})

	afterLines := strings.Split(stripANSI(m.View()), "\n")
	if len(afterLines) != len(beforeLines) {
		t.Fatalf("流量行应占用现有空行，总行数不应变化：before %d, after %d", len(beforeLines), len(afterLines))
	}
	if afterLines[3] == "" {
		t.Fatal("流量行应当出现在标题区与列表之间的空行上")
	}
	if afterLines[len(afterLines)-2] != beforeStatus {
		t.Errorf("状态行不应因流量行改变:\nbefore %q\nafter  %q", beforeStatus, afterLines[len(afterLines)-2])
	}
	if afterLines[len(afterLines)-1] != beforeHelp {
		t.Errorf("底部提示不应因流量行改变:\nbefore %q\nafter  %q", beforeHelp, afterLines[len(afterLines)-1])
	}
	if got := stripANSI(m.renderList()); got != beforeList {
		t.Error("节点列表不应因流量行改变")
	}
	if got := m.listHeight(); got != beforeHeight {
		t.Errorf("列表高度不应因流量行改变: %d -> %d", beforeHeight, got)
	}
}

func TestSearchModeKeepsTheTrafficLine(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	read := startCore(t, m)
	read = feedTraffic(t, m, session, read, core.TrafficUpdate{
		State:  core.TrafficLive,
		Sample: liveTrafficSample(),
	})
	want := trafficLine(t, m)

	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("jp")})
	if !m.searching {
		t.Fatal("应当处于搜索模式")
	}
	if got := trafficLine(t, m); got != want {
		t.Errorf("搜索模式不应隐藏流量行，实际 %q", got)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := trafficLine(t, m); got != want {
		t.Errorf("提交搜索后流量行仍应可见，实际 %q", got)
	}
}

func TestSwitchingNodeKeepsTheTrafficReading(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	read := startCore(t, m)
	read = feedTraffic(t, m, session, read, core.TrafficUpdate{
		State:  core.TrafficLive,
		Sample: liveTrafficSample(),
	})
	want := trafficLine(t, m)

	m.cursor = 1 // JP-01
	_, switchCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if switchCmd == nil {
		t.Fatal("Enter 应当返回切换命令")
	}
	m.Update(switchCmd())
	if line := trafficLine(t, m); line != want {
		t.Fatalf("切换节点不应清空读数，实际 %q", line)
	}
	if session.trafficCtxs[0].Err() != nil {
		t.Fatal("切换节点不应取消实时流量观察")
	}

	next := core.TrafficSample{
		UpRate: 1024, DownRate: 1024,
		UpTotal:   core.TrafficTotal{Bytes: 5 * 1024, Reported: true},
		DownTotal: core.TrafficTotal{Bytes: 6 * 1024, Reported: true},
	}
	feedTraffic(t, m, session, read, core.TrafficUpdate{State: core.TrafficLive, Sample: next})
	if line := trafficLine(t, m); line != "流量  ↑ 1.0 KiB/s  ↓ 1.0 KiB/s  ·  累计 ↑ 5.0 KiB  ↓ 6.0 KiB" {
		t.Fatalf("切换节点后仍应继续收到读数，实际 %q", line)
	}
}

func TestRestartClearsTheReadingAndDropsOldObservationUpdates(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	read := startCore(t, m)
	read = feedTraffic(t, m, session, read, core.TrafficUpdate{
		State:  core.TrafficLive,
		Sample: liveTrafficSample(),
	})
	if line := trafficLine(t, m); line == "" {
		t.Fatal("重启前应当有读数")
	}
	oldRead := read

	_, restartCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	if restartCmd == nil {
		t.Fatal("r 应当返回重启命令")
	}
	_, newRead := m.Update(restartCmd())
	if len(session.trafficCtxs) != 2 {
		t.Fatalf("重启后应当为新的内核开始一次新观察，实际 %d 次", len(session.trafficCtxs))
	}
	if session.trafficCtxs[0].Err() == nil {
		t.Fatal("重启应当取消旧观察")
	}
	if newRead == nil {
		t.Fatal("重启成功后应当开始观察新内核")
	}
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("重启后应当清空旧读数，实际 %q", line)
	}

	// The old observation's last update is already on its way. It carries the
	// old observation's id and must not write into the new core's reading.
	oldStream := session.trafficStreams[0]
	oldStream <- core.TrafficUpdate{State: core.TrafficLive, Sample: liveTrafficSample()}
	oldMsg := oldRead()
	if _, ok := oldMsg.(trafficMsg); !ok {
		t.Fatalf("旧观察应当留下一条迟到消息，实际 %T", oldMsg)
	}
	m.Update(oldMsg)
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("旧观察的迟到更新不应覆盖新内核的读数，实际 %q", line)
	}

	feedTraffic(t, m, session, newRead, core.TrafficUpdate{State: core.TrafficWaiting})
	if line := trafficLine(t, m); line != "流量  ↑ —  ↓ —" {
		t.Fatalf("新内核应当从等待首样本开始，实际 %q", line)
	}
}

func TestStoppingTheCoreClearsTheReadingBeforeTheStopFinishes(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	read := startCore(t, m)
	read = feedTraffic(t, m, session, read, core.TrafficUpdate{
		State:  core.TrafficLive,
		Sample: liveTrafficSample(),
	})
	if line := trafficLine(t, m); line == "" {
		t.Fatal("停止前应当有读数")
	}

	_, stopCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	if stopCmd == nil {
		t.Fatal("s 应当返回停止命令")
	}
	// The core is on its way out: its reading must already be gone, not wait
	// for the stop to answer.
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("发起停止时流量行就应当消失，实际 %q", line)
	}
	if session.trafficCtxs[0].Err() == nil {
		t.Fatal("发起停止时应当立即取消实时流量观察")
	}

	// A failed stop leaves no core behind; the reading of the old one must not
	// come back through the error path.
	m.Update(stoppedMsg{err: errors.New("停止失败")})
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("停止失败后旧读数不应回来，实际 %q", line)
	}

	// A late update from the cancelled observation is dropped too.
	session.trafficStreams[0] <- core.TrafficUpdate{State: core.TrafficLive, Sample: liveTrafficSample()}
	m.Update(read())
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("旧观察的迟到更新不应恢复已清空的流量行，实际 %q", line)
	}
}

func TestRestartingTheCoreClearsTheReadingBeforeTheRestartFinishes(t *testing.T) {
	session := &fakeSession{nodes: testNodes()}
	m := newTestModel(t, session, false)
	read := startCore(t, m)
	read = feedTraffic(t, m, session, read, core.TrafficUpdate{
		State:  core.TrafficLive,
		Sample: liveTrafficSample(),
	})
	if line := trafficLine(t, m); line == "" {
		t.Fatal("重启前应当有读数")
	}

	_, restartCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	if restartCmd == nil {
		t.Fatal("r 应当返回重启命令")
	}
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("发起重启时流量行就应当消失，实际 %q", line)
	}
	if session.trafficCtxs[0].Err() == nil {
		t.Fatal("发起重启时应当立即取消旧观察")
	}

	// A failed restart still leaves the old core gone; its reading must not
	// come back.
	m.Update(restartedMsg{node: "HK-01", err: errors.New("重启失败")})
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("重启失败后旧读数不应回来，实际 %q", line)
	}

	session.trafficStreams[0] <- core.TrafficUpdate{State: core.TrafficLive, Sample: liveTrafficSample()}
	m.Update(read())
	if line := trafficLine(t, m); line != "" {
		t.Fatalf("旧观察的迟到更新不应恢复已清空的流量行，实际 %q", line)
	}
}

func TestQuittingCancelsTheTrafficObservationWithoutWaiting(t *testing.T) {
	for _, keep := range []bool{false, true} {
		name := "停止内核后退出"
		if keep {
			name = "--keep 保留内核"
		}
		t.Run(name, func(t *testing.T) {
			session := &fakeSession{nodes: testNodes()}
			m := newTestModel(t, session, keep)
			read := startCore(t, m)
			feedTraffic(t, m, session, read, core.TrafficUpdate{
				State:  core.TrafficLive,
				Sample: liveTrafficSample(),
			})

			observed := session.trafficCtxs[0]
			_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
			if cmd == nil {
				t.Fatal("q 应当返回退出命令")
			}
			if observed.Err() == nil {
				t.Fatal("退出应当立即取消实时流量观察")
			}
			msg := cmd()
			if keep {
				if _, ok := msg.(tea.QuitMsg); !ok {
					t.Fatalf("--keep 时应当直接退出，实际 %T", msg)
				}
				return
			}
			if _, ok := msg.(quitMsg); !ok {
				t.Fatalf("应当先停内核再退出，实际 %T", msg)
			}
		})
	}
}
