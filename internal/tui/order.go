package tui

import (
	"sort"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"onehop/internal/core"
	"onehop/internal/subscription"
)

// sortOrder is how the list arranges its rows.
type sortOrder int

const (
	// orderSubscription keeps the subscription's own sequence. The author's
	// arrangement is information too, and it is the order the user arrived with.
	orderSubscription sortOrder = iota
	// orderRelay puts the lowest 经节点延迟 first, which is what measuring is for:
	// the best node surfaces instead of staying on row 87.
	orderRelay
)

// orderLabel is what the status line calls an order.
func orderLabel(order sortOrder) string {
	if order == orderRelay {
		return "按经节点延迟升序"
	}
	return "订阅原顺序"
}

// toggleOrder switches between the two orders and says which one is active.
//
// The reorder happens here, not when a result arrives: rows that move under an
// in-flight … marker are unusable, and o is an explicit request to look at the
// list in another arrangement, so it may move the rows at once even mid-batch.
func (m *model) toggleOrder() (tea.Model, tea.Cmd) {
	switch m.order {
	case orderRelay:
		m.order = orderSubscription
	default:
		m.order = orderRelay
	}
	m.applyFilter()
	m.failing = false
	m.status = "顺序: " + orderLabel(m.order)
	return m, nil
}

// orderIndices returns visible reordered according to order, as a new slice.
//
// It is pure — nodes, indices and results in, indices out — so the ordering can
// be checked without a model, a terminal or a session. Whatever the order, the
// answer is a permutation of visible: filtering decides which rows exist, this
// decides only where they sit.
func orderIndices(nodes []subscription.Node, visible []int, order sortOrder, measurements map[string]core.Measurement) []int {
	ordered := append([]int(nil), visible...)
	if order != orderRelay {
		return ordered
	}
	// Stable, twice over: the nodes without a number must keep the subscription
	// order among themselves, and equal readings must not shuffle either.
	sort.SliceStable(ordered, func(i, j int) bool {
		return relayRanksBefore(nodes[ordered[i]].Name, nodes[ordered[j]].Name, measurements)
	})
	return ordered
}

// relayRanksBefore reports whether a's reading puts it ahead of b's. A node with
// no usable number — 未测, 不适用 or 失败 — ranks after every node that has one,
// and two such nodes keep their relative order, which is what makes the sort
// stable for the tail.
func relayRanksBefore(a, b string, measurements map[string]core.Measurement) bool {
	left, leftOK := relayLatency(a, measurements)
	right, rightOK := relayLatency(b, measurements)
	if !leftOK || !rightOK {
		return leftOK && !rightOK
	}
	return left < right
}

// relayLatency is the number an order can use, if there is one.
//
// A 失效 number still counts: it was a real reading of a real node, and
// re-sorting the list the moment a core stops would throw the user's place away
// for a number that has not changed.
func relayLatency(name string, measurements map[string]core.Measurement) (time.Duration, bool) {
	result, ok := measurements[name]
	if !ok || result.Relay.Verdict != core.VerdictMeasured {
		return 0, false
	}
	return result.Relay.Latency, true
}
