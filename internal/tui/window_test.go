package tui

import (
	"fmt"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"onehop/internal/subscription"
)

// scrollingModel is a list long enough to scroll, drawn in a window five rows
// tall so every edge is a few keys away.
func scrollingModel(t *testing.T, count int) *model {
	t.Helper()
	nodes := make([]subscription.Node, count)
	for i := range nodes {
		nodes[i] = subscription.Node{
			Name:   fmt.Sprintf("N-%02d", i),
			Type:   "ss",
			Server: "203.0.113.10",
			Port:   8388 + i,
		}
	}
	m := newTestModel(t, &fakeSession{nodes: nodes}, false)
	m.height = 12 // listHeight is 12-7 = 5
	return m
}

// TestWindowTopMovesOnlyAtTheEdge pins the window rule: the window is the
// cursor's window, not the other way round. A cursor inside it changes nothing;
// one row past either edge moves the window by exactly one row.
func TestWindowTopMovesOnlyAtTheEdge(t *testing.T) {
	tests := []struct {
		name                             string
		top, cursor, height, total, want int
	}{
		{"光标在窗口中间，窗口不动", 5, 6, 3, 20, 5},
		{"光标走到窗口底边，窗口仍不动", 5, 7, 3, 20, 5},
		{"光标越过底边一行，窗口下移一行", 5, 8, 3, 20, 6},
		{"光标走到窗口顶边，窗口仍不动", 5, 5, 3, 20, 5},
		{"光标越过顶边一行，窗口上移一行", 5, 4, 3, 20, 4},
		{"列表短于窗口，窗口贴顶", 3, 2, 10, 5, 0},
		{"空列表没有窗口", 4, 0, 10, 0, 0},
		{"起点越界的窗口先被夹回列表内", 99, 5, 10, 20, 5},
		{"终端变矮，光标落到窗口最后一行", 5, 7, 2, 20, 6},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := windowTop(test.top, test.cursor, test.height, test.total)
			if got != test.want {
				t.Fatalf("windowTop(top=%d, cursor=%d, height=%d, total=%d) = %d, want %d",
					test.top, test.cursor, test.height, test.total, got, test.want)
			}
		})
	}
}

// TestArrowTravelsToTheBottomBeforeTheWindowFollows is the downward half of the
// rule: the arrow walks to the bottom row of the window and the list stays put
// until the next ↓ takes the cursor out of it.
func TestArrowTravelsToTheBottomBeforeTheWindowFollows(t *testing.T) {
	m := scrollingModel(t, 30)
	height := m.listHeight()

	for i := 1; i < height; i++ {
		m.Update(tea.KeyMsg{Type: tea.KeyDown})
	}
	if m.cursor != height-1 || m.top != 0 {
		t.Fatalf("光标走到窗口最后一行时窗口不该动: cursor=%d top=%d", m.cursor, m.top)
	}
	if got := listNames(t, m)[0]; got != "N-00" {
		t.Fatalf("窗口不该动，首行是 %q", got)
	}

	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.cursor != height || m.top != 1 {
		t.Fatalf("光标越过底边后窗口才下移一行: cursor=%d top=%d", m.cursor, m.top)
	}
	if got := listNames(t, m)[0]; got != "N-01" {
		t.Fatalf("窗口应当下移一行，首行是 %q", got)
	}
}

// TestArrowTravelsToTheTopBeforeTheWindowFollows is the half the UI used to get
// wrong: ↑ moved the window at once, so the arrow was pinned to the bottom row
// the whole way back.
func TestArrowTravelsToTheTopBeforeTheWindowFollows(t *testing.T) {
	m := scrollingModel(t, 30)
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})
	if m.cursor != 29 || m.top != 25 {
		t.Fatalf("G 应当把光标和窗口都放到列表末尾: cursor=%d top=%d", m.cursor, m.top)
	}

	height := m.listHeight()
	for i := 1; i < height; i++ {
		m.Update(tea.KeyMsg{Type: tea.KeyUp})
		if m.top != 25 {
			t.Fatalf("第 %d 次 ↑ 光标还在窗口内，窗口不该动: top=%d", i, m.top)
		}
	}
	if m.cursor != 25 {
		t.Fatalf("光标应当走到窗口顶边: cursor=%d", m.cursor)
	}
	if got := listNames(t, m)[0]; got != "N-25" {
		t.Fatalf("窗口不该动，首行是 %q", got)
	}

	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	if m.cursor != 24 || m.top != 24 {
		t.Fatalf("光标越过顶边后窗口才上移一行: cursor=%d top=%d", m.cursor, m.top)
	}
	if got := listNames(t, m)[0]; got != "N-24" {
		t.Fatalf("窗口应当上移一行，首行是 %q", got)
	}
}

// TestPageKeysMoveTheCursorAndWindowTogether keeps paging honest: the cursor
// keeps its row, so PgDn is a page and not a one-row scroll with a jump on top.
func TestPageKeysMoveTheCursorAndWindowTogether(t *testing.T) {
	m := scrollingModel(t, 30)
	m.cursorClamp(2)

	m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	if m.cursor != 7 || m.top != 5 {
		t.Fatalf("PgDn 应当保持光标在第 2 行: cursor=%d top=%d", m.cursor, m.top)
	}

	m.Update(tea.KeyMsg{Type: tea.KeyPgUp})
	if m.cursor != 2 || m.top != 0 {
		t.Fatalf("PgUp 应当回到原处: cursor=%d top=%d", m.cursor, m.top)
	}

	// There is no page after the last one: neither the cursor nor the window moves.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})
	m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	if m.cursor != 29 || m.top != 25 {
		t.Fatalf("到底后 PgDn 不该动: cursor=%d top=%d", m.cursor, m.top)
	}
}

// TestHomeAndEndShowTheFirstAndLastPage: the jump lands on a page boundary, not
// on a cursor row with the window left behind.
func TestHomeAndEndShowTheFirstAndLastPage(t *testing.T) {
	m := scrollingModel(t, 30)

	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})
	if m.cursor != 29 || m.top != 25 {
		t.Fatalf("G 应当看到最后一页: cursor=%d top=%d", m.cursor, m.top)
	}

	m.Update(tea.KeyMsg{Type: tea.KeyHome})
	if m.cursor != 0 || m.top != 0 {
		t.Fatalf("Home 应当看到第一页: cursor=%d top=%d", m.cursor, m.top)
	}

	m.Update(tea.KeyMsg{Type: tea.KeyEnd})
	if m.cursor != 29 || m.top != 25 {
		t.Fatalf("End 应当和 G 一样: cursor=%d top=%d", m.cursor, m.top)
	}

	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("g")})
	if m.cursor != 0 || m.top != 0 {
		t.Fatalf("g 应当和 Home 一样: cursor=%d top=%d", m.cursor, m.top)
	}
}

// TestResizeKeepsTheCursorInTheWindow: a shorter terminal shrinks the window
// around the cursor, and a taller one re-clamps it inside the list.
func TestResizeKeepsTheCursorInTheWindow(t *testing.T) {
	m := scrollingModel(t, 30)
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})

	m.Update(tea.WindowSizeMsg{Width: 100, Height: 8})
	if m.listHeight() != 3 || m.top != 27 {
		t.Fatalf("窗口应收成 3 行并把光标留在底边: height=%d top=%d", m.listHeight(), m.top)
	}
	if names := listNames(t, m); names[len(names)-1] != "N-29" {
		t.Fatalf("光标行应当还在屏幕里: %v", names)
	}

	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	if m.listHeight() != 17 || m.top != 13 {
		t.Fatalf("窗口变高后应当贴住最后一页: height=%d top=%d", m.listHeight(), m.top)
	}
}

// TestFilterKeepsTheCursorNodeAndRevealsIt: a rebuilt list keeps the node the
// user was looking at, and the window follows that node rather than resetting to
// the top of the results.
func TestFilterKeepsTheCursorNodeAndRevealsIt(t *testing.T) {
	m := scrollingModel(t, 30)
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})

	m.searching = true
	m.query = "N-2"
	m.applyFilter()

	if m.cursor != 9 {
		t.Fatalf("光标应当留在 N-29 上，它现在是最后一行: cursor=%d", m.cursor)
	}
	if got := m.nodes[m.visible[m.cursor]].Name; got != "N-29" {
		t.Fatalf("光标指到了 %q", got)
	}
	if m.top != 5 {
		t.Fatalf("窗口应当跟着光标走: top=%d", m.top)
	}

	m.query = ""
	m.applyFilter()
	if m.cursor != 29 || m.top != 25 {
		t.Fatalf("清空搜索后应当回到列表末尾: cursor=%d top=%d", m.cursor, m.top)
	}
}

// TestScrollKeysOnEmptyListDoNotPanic: with nothing to scroll, every scroll key
// is a no-op rather than a window built from an empty list.
func TestScrollKeysOnEmptyListDoNotPanic(t *testing.T) {
	m := newTestModel(t, &fakeSession{}, false)
	keys := []tea.KeyMsg{
		{Type: tea.KeyUp},
		{Type: tea.KeyDown},
		{Type: tea.KeyPgUp},
		{Type: tea.KeyPgDown},
		{Type: tea.KeyHome},
		{Type: tea.KeyRunes, Runes: []rune("G")},
	}
	for _, key := range keys {
		m.Update(key)
	}
	if m.cursor != 0 || m.top != 0 {
		t.Fatalf("空列表不该有光标或窗口: cursor=%d top=%d", m.cursor, m.top)
	}
}
