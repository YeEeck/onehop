package core

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"onehop/internal/subscription"
)

// batchCore is a running core that measures relays through a fake. It records
// every node it was asked about, and how many calls were in flight at once,
// which is how a test proves both the skip rule and the worker cap.
type batchCore struct {
	fakeInstance
	latency time.Duration
	// block holds every call until the batch is cancelled, so a test can look at
	// a batch that is still running.
	block bool
	// started is closed by the first call, so a test can wait for the relay phase
	// without sleeping.
	started chan struct{}

	once     sync.Once
	inFlight atomic.Int64
	peak     atomic.Int64

	mu    sync.Mutex
	calls []string
}

func newBatchCore(block bool) *batchCore {
	return &batchCore{latency: 100 * time.Millisecond, block: block, started: make(chan struct{})}
}

func (c *batchCore) MeasureRelay(ctx context.Context, node, _ string, _ time.Duration) (time.Duration, error) {
	c.mu.Lock()
	c.calls = append(c.calls, node)
	c.mu.Unlock()

	c.once.Do(func() { close(c.started) })
	current := c.inFlight.Add(1)
	c.raisePeak(current)

	if c.block {
		<-ctx.Done()
	} else {
		// Hold the call long enough for the other workers to pile up behind it:
		// a cap that is too high then shows up as a peak above the constant,
		// while a correct cap simply never exceeds it.
		time.Sleep(5 * time.Millisecond)
	}

	c.inFlight.Add(-1)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return c.latency, nil
}

// raisePeak publishes current as the peak if it is higher.
func (c *batchCore) raisePeak(current int64) {
	for {
		high := c.peak.Load()
		if current <= high || c.peak.CompareAndSwap(high, current) {
			return
		}
	}
}

// recorded returns the nodes the core was asked about, in call order.
func (c *batchCore) recorded() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

// recordedSet returns the same names as a set.
func (c *batchCore) recordedSet() map[string]bool {
	seen := make(map[string]bool)
	for _, name := range c.recorded() {
		seen[name] = true
	}
	return seen
}

// nodesAt builds count nodes with distinct names that all point at one live
// loopback listener, so their handshakes succeed quickly without leaving the
// machine.
func nodesAt(t *testing.T, count int, host string, port int) ([]subscription.Node, []string) {
	t.Helper()
	nodes := make([]subscription.Node, 0, count)
	names := make([]string, 0, count)
	for index := 0; index < count; index++ {
		name := fmt.Sprintf("N%02d", index)
		nodes = append(nodes, subscription.Node{Name: name, Type: "ss", Server: host, Port: port})
		names = append(names, name)
	}
	return nodes, names
}

// readAll drains a batch to its close, failing the test if the batch never ends.
func readAll(t *testing.T, results <-chan Measurement) []Measurement {
	t.Helper()
	var out []Measurement
	deadline := time.After(10 * time.Second)
	for {
		select {
		case result, ok := <-results:
			if !ok {
				return out
			}
			out = append(out, result)
		case <-deadline:
			t.Fatalf("批量测试没有在 10s 内结束，已收到 %d 条", len(out))
		}
	}
}

func TestMeasureManyReportsEveryNodeOnce(t *testing.T) {
	_, host, port := listenLocal(t)
	nodes, names := nodesAt(t, 12, host, port)
	session := newMeasureSession(t, nodes)

	// An unknown name and a repeat are what a caller that lost sync would pass;
	// neither may turn into an extra result or a missing one.
	requested := append(append([]string(nil), names...), "missing", names[0])
	results := readAll(t, session.MeasureMany(context.Background(), requested))

	if len(results) != len(names) {
		t.Fatalf("应当每个节点一条结果（共 %d 条），实际 %d 条", len(names), len(results))
	}
	seen := make(map[string]bool, len(results))
	for _, result := range results {
		if result.Node == "" {
			t.Fatal("结果必须自带节点名：并发下到达顺序说明不了它属于谁")
		}
		if seen[result.Node] {
			t.Fatalf("%s 被报告了两次", result.Node)
		}
		seen[result.Node] = true
		if seen["missing"] {
			t.Fatal("列表里没有的节点不应有结果")
		}
		if result.Handshake.Verdict != VerdictMeasured {
			t.Errorf("%s 的握手应当测得数字，实际 %v（%v）", result.Node, result.Handshake.Verdict, result.Handshake.Err)
		}
		// No core is running, so the relay half is skipped rather than failed.
		if result.Relay.Verdict != VerdictNeedsCore {
			t.Errorf("%s 没有内核时经节点应当是 NeedsCore，实际 %v", result.Node, result.Relay.Verdict)
		}
	}
	for _, name := range names {
		if !seen[name] {
			t.Errorf("缺少 %s 的结果", name)
		}
	}
}

func TestMeasureManySkipsRelayWhenTheHandshakeFailed(t *testing.T) {
	_, liveHost, livePort := listenLocal(t)
	closed, deadHost, deadPort := listenLocal(t)
	closed.Close()

	core := newBatchCore(false)
	session := newRelaySession(t, []subscription.Node{
		{Name: "DEAD", Type: "ss", Server: deadHost, Port: deadPort},
		{Name: "LIVE", Type: "ss", Server: liveHost, Port: livePort},
		{Name: "HY2", Type: "hysteria2", Server: deadHost, Port: deadPort},
	}, core, "", 0)
	if err := session.Start(context.Background(), "LIVE"); err != nil {
		t.Fatalf("Start: %v", err)
	}

	byNode := make(map[string]Measurement)
	for _, result := range readAll(t, session.MeasureMany(context.Background(), []string{"DEAD", "LIVE", "HY2"})) {
		byNode[result.Node] = result
	}
	if len(byNode) != 3 {
		t.Fatalf("三个节点都应当有一条结果，实际 %d 条", len(byNode))
	}

	deadNode := byNode["DEAD"]
	if deadNode.Handshake.Verdict != VerdictFailed {
		t.Fatalf("端口已关闭的节点握手应当失败，实际 %v", deadNode.Handshake.Verdict)
	}
	// The relay was never asked of the core, so its verdict says "nothing to
	// report" instead of inventing a second failure.
	if deadNode.Relay.Verdict != VerdictNotApplicable {
		t.Errorf("握手失败的节点跳过经节点，应当是 NotApplicable，实际 %v", deadNode.Relay.Verdict)
	}
	if deadNode.Relay.Err != nil || deadNode.Relay.Latency != 0 {
		t.Errorf("跳过的经节点不应留下耗时或错误: %#v", deadNode.Relay)
	}

	asked := core.recordedSet()
	if asked["DEAD"] {
		t.Error("握手失败的节点不应再发起经节点调用")
	}
	for _, name := range []string{"LIVE", "HY2"} {
		if !asked[name] {
			t.Errorf("%s 应当照常测经节点，实际调用 %v", name, core.recorded())
		}
	}
	// The live node kept its handshake number all the way to its result.
	if byNode["LIVE"].Handshake.Verdict != VerdictMeasured {
		t.Errorf("LIVE 的握手应当测得数字，实际 %v", byNode["LIVE"].Handshake.Verdict)
	}
	if byNode["LIVE"].Relay.Latency != core.latency {
		t.Errorf("LIVE 的经节点延迟 = %v, want %v", byNode["LIVE"].Relay.Latency, core.latency)
	}
	// A UDP 传输节点 skips phase 1 by construction but still goes to phase 2.
	if byNode["HY2"].Handshake.Verdict != VerdictNotApplicable {
		t.Errorf("UDP 传输节点的握手应当是 不适用，实际 %v", byNode["HY2"].Handshake.Verdict)
	}
	if byNode["HY2"].Relay.Verdict != VerdictMeasured {
		t.Errorf("UDP 传输节点应当照常测经节点，实际 %v（%v）", byNode["HY2"].Relay.Verdict, byNode["HY2"].Relay.Err)
	}
}

func TestMeasureManyCapsRelayConcurrency(t *testing.T) {
	_, host, port := listenLocal(t)
	nodes, names := nodesAt(t, 40, host, port)
	core := newBatchCore(false)
	session := newRelaySession(t, nodes, core, "", 0)
	if err := session.Start(context.Background(), names[0]); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if got := len(readAll(t, session.MeasureMany(context.Background(), names))); got != len(names) {
		t.Fatalf("应当收到 %d 条结果，实际 %d 条", len(names), got)
	}
	peak := int(core.peak.Load())
	if peak > RelayWorkers {
		t.Errorf("经节点阶段并发峰值 %d 超过上限 %d", peak, RelayWorkers)
	}
	if peak < 2 {
		t.Errorf("并发峰值只有 %d，这个测试没有真正并发过", peak)
	}
}

func TestForEachConcurrentlyRespectsTheWorkerCap(t *testing.T) {
	// The two numbers are the spec's politeness budget for a sweep, not an
	// implementation detail, so pin them here.
	if HandshakeWorkers != 16 || RelayWorkers != 4 {
		t.Fatalf("阶段并发应当是 16 / 4，实际 %d / %d", HandshakeWorkers, RelayWorkers)
	}

	for _, workers := range []int{HandshakeWorkers, RelayWorkers} {
		var inFlight, peak atomic.Int64
		forEachConcurrently(context.Background(), workers, 200, func(context.Context, int) {
			current := inFlight.Add(1)
			for {
				high := peak.Load()
				if current <= high || peak.CompareAndSwap(high, current) {
					break
				}
			}
			time.Sleep(time.Millisecond)
			inFlight.Add(-1)
		})
		if high := int(peak.Load()); high > workers {
			t.Errorf("workers=%d 时并发峰值 %d 超过上限", workers, high)
		} else if high < 2 {
			t.Errorf("workers=%d 时并发峰值只有 %d，这个测试没有真正并发过", workers, high)
		}
	}
}

func TestMeasureManyStopsWhenCancelled(t *testing.T) {
	_, host, port := listenLocal(t)
	nodes, names := nodesAt(t, 40, host, port)
	core := newBatchCore(true) // every relay call waits for the cancellation
	session := newRelaySession(t, nodes, core, "", 0)
	if err := session.Start(context.Background(), names[0]); err != nil {
		t.Fatalf("Start: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	results := session.MeasureMany(ctx, names)
	select {
	case <-core.started:
	case <-time.After(5 * time.Second):
		t.Fatal("握手阶段之后没有进入经节点阶段")
	}
	cancel()

	// The channel has to close on its own: no result is read after the cancel,
	// so a worker blocked on a send would keep it open forever.
	received := readAll(t, results)
	if len(received) >= len(names) {
		t.Errorf("取消后不应把整批测完，实际收到 %d 条", len(received))
	}
	if calls := len(core.recorded()); calls >= len(names) {
		t.Errorf("取消后不应再发起新的经节点请求，实际调用 %d 次", calls)
	}
}

func TestMeasureManyClosedContextDoesNoWork(t *testing.T) {
	_, host, port := listenLocal(t)
	nodes, names := nodesAt(t, 8, host, port)
	core := newBatchCore(false)
	session := newRelaySession(t, nodes, core, "", 0)
	if err := session.Start(context.Background(), names[0]); err != nil {
		t.Fatalf("Start: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	results := session.MeasureMany(ctx, names)
	select {
	case _, ok := <-results:
		if ok {
			t.Error("已取消的批量不应发出任何结果")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("已取消的批量应当立刻关闭 channel")
	}
	if calls := core.recorded(); len(calls) != 0 {
		t.Errorf("已取消的批量不应发请求，实际 %v", calls)
	}
}

func TestMeasureManyOverAnEmptyListCloses(t *testing.T) {
	session := newMeasureSession(t, []subscription.Node{
		{Name: "A", Type: "ss", Server: "203.0.113.1", Port: 8388},
	})

	for _, names := range [][]string{nil, {}} {
		results := session.MeasureMany(context.Background(), names)
		select {
		case _, ok := <-results:
			if ok {
				t.Error("空批量不应发出结果")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("空批量应当立刻关闭 channel")
		}
	}
}
