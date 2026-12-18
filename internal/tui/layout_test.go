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

// uncertainDisplayRune are the runes terminals are known to count differently
// from the renderer: flags and emoji, and the selectors and joiners they are
// built from. The screen's own marks (— · ▸ ● ✗ …) are not in it: every terminal
// onehop runs in counts those the way the width model does.
func uncertainDisplayRune(r rune) bool {
	return (r >= 0x1F000 && r <= 0x1FAFF) || // emoji, region indicators, tags
		(r >= 0xFE00 && r <= 0xFE0F) || // variation selectors
		r == 0x200D || r == 0x20E3 || // ZWJ, combining keycap
		(r >= 0xE0020 && r <= 0xE007F) // tag characters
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
						// The layout and the terminal have to agree on every glyph:
						// a flag or emoji drawn 4 cells wide where the width model
						// counted 2 shifts every column after it and cuts the last.
						for _, r := range line {
							if uncertainDisplayRune(r) {
								t.Fatalf("第 %d 行还画着宽度不确定的字形 %U: %q", index+1, r, stripANSI(line))
							}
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
// reading's "ms". The flag is shown as its two letters, which every terminal
// counts the way the width model does.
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
	if !strings.Contains(plain, "HK 香港") {
		t.Fatalf("状态消息里应当把国旗显示成两位字母，实际 %q", plain)
	}
	for _, r := range plain {
		if uncertainDisplayRune(r) {
			t.Fatalf("状态行不应再出现宽度不确定的字形 %U: %q", r, plain)
		}
	}

	// The rows too: the name the list draws is the letters, and the row still
	// ends exactly on the last cell of the frame.
	row := stripANSI(rowLine(t, m.View(), "HK 香港"))
	if strings.ContainsFunc(row, uncertainDisplayRune) {
		t.Fatalf("列表行不应再出现宽度不确定的字形: %q", row)
	}
	if got := ansi.StringWidth(row); got != m.width {
		t.Fatalf("列表行应当正好 %d 格，实际 %d 格: %q", m.width, got, row)
	}
}

// TestDisplayTextKeepsWidthsTerminalIndependent pins what survives into the
// screen: glyphs every terminal counts the same way, with a flag standing in as
// its two ASCII letters.
func TestDisplayTextKeepsWidthsTerminalIndependent(t *testing.T) {
	cases := []struct{ text, want string }{
		{"\U0001F1ED\U0001F1F0 香港01", "HK 香港01"},
		{"\U0001F1EF\U0001F1F5日本01", "JP日本01"},
		{"\U0001F1ED\U0001F1F0\U0001F1EF\U0001F1F5 双旗", "HKJP 双旗"},
		{"\u2708\ufe0f 东京", " 东京"},
		{"香港 \U0001F680 01", "香港  01"},
		{"1\ufe0f\u20e3 号", "1 号"},
		{"纯中文名", "纯中文名"},
		{"plain ASCII 123", "plain ASCII 123"},
		{"\U0001F1ED", "?"}, // a lone indicator is not a letter, and not a name
		{"\U0001F680", "?"}, // nothing readable left after the emoji is dropped
	}
	for _, tc := range cases {
		got := displayText(tc.text)
		if got != tc.want {
			t.Errorf("displayText(%q) = %q，期望 %q", tc.text, got, tc.want)
		}
		if strings.ContainsFunc(got, uncertainWidth) {
			t.Errorf("displayText(%q) = %q 仍带宽度不确定的字形", tc.text, got)
		}
	}
}

// TestSearchMatchesTheDisplayedFlagName: the list shows HK where the name holds
// 🇭🇰, so typing what is on screen has to find the node.
func TestSearchMatchesTheDisplayedFlagName(t *testing.T) {
	m := layoutModel(t, 2)
	m.searching = true
	m.query = "hk"
	m.applyFilter()
	if len(m.visible) != 1 || m.nodes[m.visible[0]].Name != m.nodes[0].Name {
		t.Fatalf("搜索 HK 应当命中国旗节点，实际可见 %d 条", len(m.visible))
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
