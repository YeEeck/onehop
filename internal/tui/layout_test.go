package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"onehop/internal/subscription"
)

// colourable forces the colour profile a real terminal would have, so the frame
// this file measures carries the escape sequences the renderer has to skip. The
// profile is global, hence the restore.
func colourRender(t *testing.T) {
	t.Helper()
	previous := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(previous) })
}

// flagNodes are shaped like a real 机场 subscription: every name begins with a
// regional-indicator flag, which is two cells on screen and one rune pair in the
// text. Names like these are what the width arithmetic has to survive.
func flagNodes(count int) []subscription.Node {
	flags := []string{"\U0001F1ED\U0001F1F0", "\U0001F1EF\U0001F1F5", "\U0001F1F8\U0001F1EC", "\U0001F1FA\U0001F1F8"}
	regions := []string{"香港", "日本", "新加坡", "美国"}
	nodes := make([]subscription.Node, count)
	for i := range nodes {
		region := i % len(regions)
		nodes[i] = subscription.Node{
			Name:   fmt.Sprintf("%s %s 线路%02d", flags[region], regions[region], i+1),
			Type:   "vmess",
			Server: fmt.Sprintf("203.0.113.%d", i+1),
			Port:   443,
		}
	}
	return nodes
}

// layoutModel is a running session with a flag-named node selected, so the frame
// has something to draw in every band: the core line, the traffic slot, the list
// and the readings.
func layoutModel(t *testing.T, count int) *model {
	t.Helper()
	nodes := flagNodes(count)
	session := &fakeSession{
		nodes:    nodes,
		running:  true,
		selected: nodes[0].Name,
		addr:     "127.0.0.1:7899",
	}
	m := newTestModel(t, session, false)
	m.state = session.State()
	return m
}

// rawStatusLine is the status line with its escapes intact: the renderer decides
// what survives by the width it measures, so a test about a cut tail must look at
// the same string it does.
func rawStatusLine(t *testing.T, m *model) string {
	t.Helper()
	lines := strings.Split(m.View(), "\n")
	if len(lines) < 2 {
		t.Fatalf("view 太短，没有状态行:\n%s", m.View())
	}
	return lines[len(lines)-2]
}

// TestFrameNeverExceedsTheTerminal is the invariant the whole layout hangs on: a
// line wider than the terminal is truncated by the renderer from the right — where
// the 经节点 number sits — and a frame taller than the terminal loses its top rows,
// which is where the title lives.
func TestFrameNeverExceedsTheTerminal(t *testing.T) {
	colourRender(t)

	widths := []int{20, 30, 40, 60, 79, 80, 99, 100, 101, 120, 160}
	heights := []int{11, 16, 24, 40}
	counts := []int{3, 57}
	for _, width := range widths {
		for _, height := range heights {
			for _, count := range counts {
				t.Run(fmt.Sprintf("%d列%d行%d节点", width, height, count), func(t *testing.T) {
					m := layoutModel(t, count)
					m.width, m.height = width, height

					lines := strings.Split(m.View(), "\n")
					if len(lines) > height {
						t.Fatalf("帧有 %d 行，终端只有 %d 行:\n%s", len(lines), height, stripANSI(m.View()))
					}
					for index, line := range lines {
						if got := ansi.StringWidth(line); got > width {
							t.Fatalf("第 %d 行 %d 格，超过终端 %d 格: %q", index+1, got, width, stripANSI(line))
						}
					}

					// The title and the config name are the rows Bubble Tea drops
					// first when a frame is too tall, so their presence is the
					// vertical half of the same invariant.
					if plain := stripANSI(lines[0]); !strings.Contains(plain, "onehop") {
						t.Fatalf("第一行应当是标题: %q", plain)
					}
					if plain := stripANSI(lines[1]); !strings.Contains(plain, "airport.yaml") {
						t.Fatalf("第二行应当是配置文件名: %q", plain)
					}
					if plain := stripANSI(lines[len(lines)-1]); !strings.Contains(plain, "q 退出") {
						t.Fatalf("最后一行应当是按键提示: %q", plain)
					}

					// A list longer than the window says where the cursor is, one row
					// above the status line.
					if count > m.listHeight() {
						if plain := stripANSI(lines[len(lines)-3]); !strings.Contains(plain, fmt.Sprintf("… 1/%d", count)) {
							t.Fatalf("列表溢出时倒数第三行应当是滚动指示: %q", plain)
						}
					}
				})
			}
		}
	}
}

// TestRowsEndAtTheSameColumnAsTheirLabels: the numeric columns are right-aligned,
// so "the label sits over its cells" means both end at the same cell. It is the
// off-by-one that made the 握手 label hang one cell to the right of its numbers.
func TestRowsEndAtTheSameColumnAsTheirLabels(t *testing.T) {
	colourRender(t)

	for _, width := range []int{100, 101, 120, 160} {
		m := layoutModel(t, 4)
		m.width, m.height = width, 24
		pressMeasure(t, m)

		header := ansi.StringWidth(columnHeader(t, m))
		if header != width {
			t.Errorf("%d 列: 列标题应当右对齐到第 %d 列，实际 %d", width, width, header)
		}

		list := strings.Split(m.renderList(), "\n")
		for number, line := range list[1:] {
			if got := ansi.StringWidth(line); got != width {
				t.Errorf("%d 列: 第 %d 行应当正好 %d 格，实际 %d: %q", width, number+1, width, got, stripANSI(line))
			}
		}

		row := stripANSI(rowLine(t, m.View(), "香港"))
		// The 经节点 reading ends on the last cell of the frame, and the 握手 one
		// ends where its own label does: one separator and one 经节点 column
		// earlier.
		for _, cell := range []struct {
			text string
			end  int
		}{
			{"245ms", width},
			{"12ms", width - 1 - relayWidth},
		} {
			at := strings.Index(row, cell.text)
			if at < 0 {
				t.Fatalf("%d 列: 行里没有 %q: %q", width, cell.text, row)
			}
			if got := ansi.StringWidth(row[:at]) + ansi.StringWidth(cell.text); got != cell.end {
				t.Errorf("%d 列: %q 应当结束在第 %d 格，实际第 %d 格: %q", width, cell.text, cell.end, got, row)
			}
		}

		label := stripANSI(columnHeader(t, m))
		at := strings.Index(label, "握手")
		if at < 0 {
			t.Fatalf("%d 列: 列标题里没有握手: %q", width, label)
		}
		if got := ansi.StringWidth(label[:at]) + ansi.StringWidth("握手"); got != width-1-relayWidth {
			t.Errorf("%d 列: 握手标签应当结束在第 %d 格（握手列的右边缘），实际第 %d 格", width, width-1-relayWidth, got)
		}
	}
}

// TestFlagNamesKeepTheSecondReading is the reported bug: a status message naming a
// node with a flag in it used to be one cell wider than the layout thought, so the
// renderer cut the last cell of the line — the one that carries the second
// reading's "ms".
func TestFlagNamesKeepTheSecondReading(t *testing.T) {
	colourRender(t)

	m := layoutModel(t, 3)
	m.width, m.height = 120, 24
	pressMeasure(t, m)

	status := rawStatusLine(t, m)
	if got := ansi.StringWidth(status); got != m.width {
		t.Fatalf("状态行应当正好 %d 格，实际 %d 格: %q", m.width, got, stripANSI(status))
	}
	plain := stripANSI(status)
	if !strings.HasSuffix(plain, "经节点 245ms") {
		t.Fatalf("状态行应当完整给出第二个读数，实际 %q", plain)
	}
	if !strings.Contains(plain, "\U0001F1ED\U0001F1F0") {
		t.Fatalf("这条用例要求状态消息里带国旗，实际 %q", plain)
	}
}

// TestPlanRowDropsTheAddressThenTheType: below the narrow threshold the address,
// then the type, give way to keep the name readable; the name itself only shrinks
// once nothing else is left, and the row is never wider than the terminal.
func TestPlanRowDropsTheAddressThenTheType(t *testing.T) {
	for _, width := range []int{160, 120, 100, 80, 60, 52, 40, 30, 20} {
		plan := planRow(width, 2, 9, 21, width >= twoColumnWidth)
		if got := plan.cells(); got != width {
			t.Errorf("%d 列: 行应当正好 %d 格，实际 %d（%+v）", width, width, got, plan)
		}
		if plan.typeWidth == 0 && plan.addrWidth > 0 {
			t.Errorf("%d 列: 地址应当先于类型让位: %+v", width, plan)
		}
		if (plan.typeWidth > 0 || plan.addrWidth > 0) && plan.nameWidth < minNameWidth {
			t.Errorf("%d 列: 还有别的列时名字不应低于 %d 格: %+v", width, minNameWidth, plan)
		}
		if plan.nameWidth < 1 {
			t.Errorf("%d 列: 名字至少留 1 格: %+v", width, plan)
		}
	}

	wide := planRow(160, 2, 9, 21, true)
	if wide.typeWidth != 9 || wide.addrWidth != 21 || !wide.handshake {
		t.Errorf("宽终端应当把所有列都画出来: %+v", wide)
	}

	// 52 columns: the address no longer fits next to a readable name, the type does.
	narrow := planRow(52, 2, 9, 21, false)
	if narrow.addrWidth != 0 || narrow.typeWidth != 9 || narrow.nameWidth != 27 {
		t.Errorf("52 列应当丢掉地址、留下类型: %+v", narrow)
	}

	// 30 columns: only the name and the numbers are left.
	tiny := planRow(30, 2, 9, 21, false)
	if tiny.addrWidth != 0 || tiny.typeWidth != 0 || tiny.nameWidth != 15 {
		t.Errorf("30 列应当只剩名字与数字: %+v", tiny)
	}

	if capped := planRow(160, 2, 40, 21, false); capped.typeWidth != maxTypeWidth {
		t.Errorf("类型列应当被压到 %d 格，实际 %d", maxTypeWidth, capped.typeWidth)
	}
}
