package core

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"onehop/internal/backend"
)

// streamInstance is an instance that exposes the optional 实时流量 capability.
// A test drives what its stream does through the stream function.
type streamInstance struct {
	addr   string
	stops  int
	stream func(ctx context.Context, emit func(backend.TrafficSample)) error
	// streams scripts one stream function for each WatchTraffic call, for the
	// reconnect tests. When set, stream is ignored.
	streams []func(ctx context.Context, emit func(backend.TrafficSample)) error
	calls   atomic.Int32
}

func (i *streamInstance) ProxyAddr() string   { return i.addr }
func (i *streamInstance) Select(string) error { return nil }
func (i *streamInstance) Stop(context.Context) error {
	i.stops++
	return nil
}

func (i *streamInstance) WatchTraffic(ctx context.Context, emit func(backend.TrafficSample)) error {
	n := int(i.calls.Add(1)) - 1
	if len(i.streams) > 0 {
		if n >= len(i.streams) {
			return errors.New("测试脚本没有更多流量流")
		}
		return i.streams[n](ctx, emit)
	}
	if i.stream == nil {
		return nil
	}
	return i.stream(ctx, emit)
}

// failingTrafficStream ends at once, the way a closed control API stream does.
func failingTrafficStream() func(context.Context, func(backend.TrafficSample)) error {
	return func(context.Context, func(backend.TrafficSample)) error {
		return errors.New("control API closed")
	}
}

// streamBackend returns one prepared instance to every Start.
type streamBackend struct {
	instance backend.Instance
}

func (b *streamBackend) Name() string { return "fake-stream" }
func (b *streamBackend) Start(context.Context, backend.Spec) (backend.Instance, error) {
	return b.instance, nil
}

// sampleStream turns a channel into a WatchTraffic stream: every sample sent on
// the channel is delivered to emit, and closing it ends the stream.
func sampleStream(samples <-chan backend.TrafficSample) func(context.Context, func(backend.TrafficSample)) error {
	return func(ctx context.Context, emit func(backend.TrafficSample)) error {
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case sample, ok := <-samples:
				if !ok {
					return nil
				}
				emit(sample)
			}
		}
	}
}

// fakeTrafficWait is the controllable wait seam for the reconnect tests: the
// observation says how long it would wait, and the test releases the next
// attempt by hand. No test sleeps for the real backoff.
type fakeTrafficWait struct {
	asked   chan time.Duration
	release chan struct{}
}

func (w *fakeTrafficWait) Wait(ctx context.Context, d time.Duration) bool {
	select {
	case w.asked <- d:
	case <-ctx.Done():
		return false
	}
	select {
	case <-w.release:
		return true
	case <-ctx.Done():
		return false
	}
}

// installTrafficWait replaces the session's wait seam before the observation
// starts, so every reconnect pause can be asserted and released by hand.
func installTrafficWait(session *Session) *fakeTrafficWait {
	wait := &fakeTrafficWait{
		asked:   make(chan time.Duration),
		release: make(chan struct{}),
	}
	session.trafficWait = wait
	return wait
}

// nextWait reports the pause the observation is asking for now.
func (w *fakeTrafficWait) nextWait(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-w.asked:
		return d
	case <-time.After(time.Second):
		t.Fatal("等待自动重连超时")
		return 0
	}
}

// allowNext lets the waiting observation start its next stream.
func (w *fakeTrafficWait) allowNext(t *testing.T) {
	t.Helper()
	select {
	case w.release <- struct{}{}:
	case <-time.After(time.Second):
		t.Fatal("放行重连超时")
	}
}

func nextTrafficUpdate(t *testing.T, updates <-chan TrafficUpdate) TrafficUpdate {
	t.Helper()
	select {
	case update, ok := <-updates:
		if !ok {
			t.Fatal("流量更新流提前关闭")
		}
		return update
	case <-time.After(time.Second):
		t.Fatal("等待流量更新超时")
		return TrafficUpdate{}
	}
}

func expectTrafficClosed(t *testing.T, updates <-chan TrafficUpdate) {
	t.Helper()
	select {
	case update, ok := <-updates:
		if ok {
			t.Fatalf("流量更新流应当关闭，实际收到 %#v", update)
		}
	case <-time.After(time.Second):
		t.Fatal("流量更新流没有关闭")
	}
}

func startTrafficSession(t *testing.T, instance backend.Instance) *Session {
	t.Helper()
	session, _ := newTestSession(t, &streamBackend{instance: instance})
	if err := session.Start(context.Background(), "A"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return session
}

func TestWatchTrafficWithoutCapabilityIsUnsupported(t *testing.T) {
	session, _ := newTestSession(t, &fakeBackend{})
	if err := session.Start(context.Background(), "A"); err != nil {
		t.Fatalf("Start: %v", err)
	}

	updates := session.WatchTraffic(context.Background())
	update := nextTrafficUpdate(t, updates)
	if update.State != TrafficUnsupported {
		t.Fatalf("后端不支持时应当立即得到 不支持，实际 %v", update.State)
	}
	expectTrafficClosed(t, updates)
}

func TestWatchTrafficStartsWithWaitingThenLive(t *testing.T) {
	samples := make(chan backend.TrafficSample)
	session := startTrafficSession(t, &streamInstance{addr: "127.0.0.1:7890", stream: sampleStream(samples)})

	ctx, cancel := context.WithCancel(context.Background())
	updates := session.WatchTraffic(ctx)
	if got := nextTrafficUpdate(t, updates); got.State != TrafficWaiting {
		t.Fatalf("首份样本到来前应当是 等待，实际 %v", got.State)
	}

	want := backend.TrafficSample{
		UpRate: 100, DownRate: 200,
		UpTotal:   backend.TrafficTotal{Bytes: 300, Reported: true},
		DownTotal: backend.TrafficTotal{Bytes: 400, Reported: true},
	}
	samples <- want
	got := nextTrafficUpdate(t, updates)
	if got.State != TrafficLive {
		t.Fatalf("收到样本后应当是 实时，实际 %v", got.State)
	}
	if got.Sample != want {
		t.Fatalf("实时更新应携带原始样本，实际 %#v", got.Sample)
	}

	cancel()
	expectTrafficClosed(t, updates)
}

func TestWatchTrafficIsUnavailableWhenTheStreamEndsBeforeASample(t *testing.T) {
	instance := &streamInstance{
		addr:   "127.0.0.1:7890",
		stream: failingTrafficStream(),
	}
	session := startTrafficSession(t, instance)
	wait := installTrafficWait(session)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := session.WatchTraffic(ctx)
	if got := nextTrafficUpdate(t, updates); got.State != TrafficWaiting {
		t.Fatalf("开始观察应当先进入 等待，实际 %v", got.State)
	}
	got := nextTrafficUpdate(t, updates)
	if got.State != TrafficUnavailable {
		t.Fatalf("拿到任何样本前流就失败应当得到 不可用，实际 %v", got.State)
	}
	if d := wait.nextWait(t); d != time.Second {
		t.Fatalf("失败后应当等 1 秒自动重连，实际 %v", d)
	}

	cancel()
	expectTrafficClosed(t, updates)
}

func TestWatchTrafficKeepsTheLastSampleWhenTheStreamEndsAfterASample(t *testing.T) {
	samples := make(chan backend.TrafficSample, 1)
	want := backend.TrafficSample{UpRate: 5, DownRate: 6}
	samples <- want
	close(samples)
	session := startTrafficSession(t, &streamInstance{addr: "127.0.0.1:7890", stream: sampleStream(samples)})
	wait := installTrafficWait(session)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := session.WatchTraffic(ctx)
	nextTrafficUpdate(t, updates) // waiting
	if got := nextTrafficUpdate(t, updates); got.State != TrafficLive || got.Sample != want {
		t.Fatalf("应当先得到实时样本，实际 %#v", got)
	}
	got := nextTrafficUpdate(t, updates)
	if got.State != TrafficInterrupted {
		t.Fatalf("拿到过样本后流结束应当是 采样中断，实际 %v", got.State)
	}
	if got.Sample != want {
		t.Fatalf("采样中断应当保留最后一份样本，实际 %#v", got.Sample)
	}
	if d := wait.nextWait(t); d != time.Second {
		t.Fatalf("采样中断后应当等 1 秒自动重连，实际 %v", d)
	}

	cancel()
	expectTrafficClosed(t, updates)
}

func TestWatchTrafficRetriesAFailedStreamOnItsOwn(t *testing.T) {
	recovered := make(chan backend.TrafficSample)
	instance := &streamInstance{
		addr: "127.0.0.1:7890",
		streams: []func(context.Context, func(backend.TrafficSample)) error{
			failingTrafficStream(),
			sampleStream(recovered),
		},
	}
	session := startTrafficSession(t, instance)
	wait := installTrafficWait(session)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := session.WatchTraffic(ctx)
	nextTrafficUpdate(t, updates) // waiting
	if got := nextTrafficUpdate(t, updates); got.State != TrafficUnavailable {
		t.Fatalf("首个流失败应当得到 不可用，实际 %v", got.State)
	}
	if d := wait.nextWait(t); d != time.Second {
		t.Fatalf("第一次重连前应当等 1 秒，实际 %v", d)
	}
	wait.allowNext(t)

	want := backend.TrafficSample{UpRate: 7, DownRate: 8}
	recovered <- want
	if got := nextTrafficUpdate(t, updates); got.State != TrafficLive || got.Sample != want {
		t.Fatalf("重连后的新样本应当直接恢复 实时，实际 %#v", got)
	}
	if calls := instance.calls.Load(); calls != 2 {
		t.Fatalf("应当自动打开第二个流，实际 %d 个", calls)
	}

	cancel()
	expectTrafficClosed(t, updates)
}

func TestANewSampleResetsTheTrafficRetryBackoff(t *testing.T) {
	sample := backend.TrafficSample{UpRate: 1, DownRate: 2}
	instance := &streamInstance{
		addr: "127.0.0.1:7890",
		streams: []func(context.Context, func(backend.TrafficSample)) error{
			failingTrafficStream(),
			failingTrafficStream(),
			func(_ context.Context, emit func(backend.TrafficSample)) error {
				emit(sample)
				return errors.New("control API closed")
			},
			failingTrafficStream(),
		},
	}
	session := startTrafficSession(t, instance)
	wait := installTrafficWait(session)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := session.WatchTraffic(ctx)
	nextTrafficUpdate(t, updates) // waiting
	nextTrafficUpdate(t, updates) // unavailable

	if d := wait.nextWait(t); d != time.Second {
		t.Fatalf("第一次重连等待 = %v, want 1s", d)
	}
	wait.allowNext(t)
	if d := wait.nextWait(t); d != 2*time.Second {
		t.Fatalf("第二次重连等待 = %v, want 2s", d)
	}
	wait.allowNext(t)

	// The third attempt delivers a sample and then fails. The sample proves the
	// core is answering, so the next wait starts over at the first step.
	if got := nextTrafficUpdate(t, updates); got.State != TrafficLive || got.Sample != sample {
		t.Fatalf("应当先收到重连后的实时样本，实际 %#v", got)
	}
	if got := nextTrafficUpdate(t, updates); got.State != TrafficInterrupted {
		t.Fatalf("样本后流再次失败应当是 采样中断，实际 %#v", got)
	}
	if d := wait.nextWait(t); d != time.Second {
		t.Fatalf("新样本后的下一次重连等待应重置为 1 秒，实际 %v", d)
	}
	wait.allowNext(t)
	if d := wait.nextWait(t); d != 2*time.Second {
		t.Fatalf("重置后再失败应当重新增长到 2 秒，实际 %v", d)
	}

	cancel()
	expectTrafficClosed(t, updates)
}

func TestTrafficRetryBackoffGrowsToTenSecondsAndStaysThere(t *testing.T) {
	instance := &streamInstance{addr: "127.0.0.1:7890", stream: failingTrafficStream()}
	session := startTrafficSession(t, instance)
	wait := installTrafficWait(session)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := session.WatchTraffic(ctx)
	nextTrafficUpdate(t, updates) // waiting
	nextTrafficUpdate(t, updates) // unavailable

	want := []time.Duration{
		time.Second,
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		10 * time.Second,
		10 * time.Second,
		10 * time.Second,
	}
	for i, d := range want {
		if got := wait.nextWait(t); got != d {
			t.Fatalf("第 %d 次重连等待 = %v, want %v", i+1, got, d)
		}
		if i == len(want)-1 {
			break
		}
		wait.allowNext(t)
	}

	cancel()
	expectTrafficClosed(t, updates)
}

func TestWatchTrafficStaysUnavailableThroughRetriesUntilASampleArrives(t *testing.T) {
	recovered := make(chan backend.TrafficSample)
	instance := &streamInstance{
		addr: "127.0.0.1:7890",
		streams: []func(context.Context, func(backend.TrafficSample)) error{
			failingTrafficStream(),
			failingTrafficStream(),
			sampleStream(recovered),
		},
	}
	session := startTrafficSession(t, instance)
	wait := installTrafficWait(session)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := session.WatchTraffic(ctx)
	nextTrafficUpdate(t, updates) // waiting
	if got := nextTrafficUpdate(t, updates); got.State != TrafficUnavailable {
		t.Fatalf("拿到任何样本前流失败应当是 不可用，实际 %v", got.State)
	}

	wait.nextWait(t)
	wait.allowNext(t)
	// The retry failed without a sample too. It must not announce 等待 or send
	// another 不可用 before asking for the next attempt.
	wait.nextWait(t)
	wait.allowNext(t)

	want := backend.TrafficSample{UpRate: 9, DownRate: 10}
	recovered <- want
	if got := nextTrafficUpdate(t, updates); got.State != TrafficLive || got.Sample != want {
		t.Fatalf("拿到首个样本后应当转为 实时，实际 %#v", got)
	}

	cancel()
	expectTrafficClosed(t, updates)
}

func TestWatchTrafficKeepsTheInterruptedReadingWhileItReconnects(t *testing.T) {
	last := backend.TrafficSample{UpRate: 1, DownRate: 2}
	recovered := make(chan backend.TrafficSample)
	instance := &streamInstance{
		addr: "127.0.0.1:7890",
		streams: []func(context.Context, func(backend.TrafficSample)) error{
			func(_ context.Context, emit func(backend.TrafficSample)) error {
				emit(last)
				return errors.New("control API closed")
			},
			failingTrafficStream(),
			sampleStream(recovered),
		},
	}
	session := startTrafficSession(t, instance)
	wait := installTrafficWait(session)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := session.WatchTraffic(ctx)
	nextTrafficUpdate(t, updates) // waiting
	if got := nextTrafficUpdate(t, updates); got.State != TrafficLive || got.Sample != last {
		t.Fatalf("应当先得到实时样本，实际 %#v", got)
	}
	if got := nextTrafficUpdate(t, updates); got.State != TrafficInterrupted || got.Sample != last {
		t.Fatalf("拿到样本后失败应当保留最后读数并标为采样中断，实际 %#v", got)
	}

	wait.nextWait(t)
	wait.allowNext(t)
	// A retry that fails before a new sample changes nothing on screen.
	wait.nextWait(t)
	wait.allowNext(t)

	want := backend.TrafficSample{UpRate: 3, DownRate: 4}
	recovered <- want
	if got := nextTrafficUpdate(t, updates); got.State != TrafficLive || got.Sample != want {
		t.Fatalf("重连拿到新样本后应当静默恢复 实时，实际 %#v", got)
	}

	cancel()
	expectTrafficClosed(t, updates)
}

func TestCancellingDuringARetryWaitStopsTheObservationPromptly(t *testing.T) {
	instance := &streamInstance{addr: "127.0.0.1:7890", stream: failingTrafficStream()}
	session := startTrafficSession(t, instance)
	wait := installTrafficWait(session)

	ctx, cancel := context.WithCancel(context.Background())
	updates := session.WatchTraffic(ctx)
	nextTrafficUpdate(t, updates) // waiting
	nextTrafficUpdate(t, updates) // unavailable
	wait.nextWait(t)

	cancel()
	expectTrafficClosed(t, updates)
	if calls := instance.calls.Load(); calls != 1 {
		t.Fatalf("取消后不应再打开新的流，实际 %d 个", calls)
	}
}

func TestStoppingOrRestartingDuringARetryWaitStopsTheObservation(t *testing.T) {
	cases := []struct {
		name      string
		interrupt func(*Session) error
	}{
		{"停止内核", func(s *Session) error { return s.Stop(context.Background()) }},
		{"重启内核", func(s *Session) error { return s.Restart(context.Background(), "B") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			instance := &streamInstance{addr: "127.0.0.1:7890", stream: failingTrafficStream()}
			session := startTrafficSession(t, instance)
			wait := installTrafficWait(session)

			updates := session.WatchTraffic(context.Background())
			nextTrafficUpdate(t, updates) // waiting
			nextTrafficUpdate(t, updates) // unavailable
			wait.nextWait(t)

			if err := tc.interrupt(session); err != nil {
				t.Fatalf("中断观察: %v", err)
			}
			expectTrafficClosed(t, updates)
			if calls := instance.calls.Load(); calls != 1 {
				t.Fatalf("观察结束后不应再打开新的流，实际 %d 个", calls)
			}
		})
	}
}

func TestStoppingTheCoreCancelsTheTrafficObservation(t *testing.T) {
	started := make(chan context.Context, 1)
	instance := &streamInstance{
		addr: "127.0.0.1:7890",
		stream: func(ctx context.Context, _ func(backend.TrafficSample)) error {
			started <- ctx
			<-ctx.Done()
			return ctx.Err()
		},
	}
	session := startTrafficSession(t, instance)

	updates := session.WatchTraffic(context.Background())
	nextTrafficUpdate(t, updates) // waiting
	observed := <-started

	if err := session.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if observed.Err() == nil {
		t.Fatal("停止内核应当取消实时流量观察")
	}
	expectTrafficClosed(t, updates)
}

func TestRestartingTheCoreCancelsTheTrafficObservation(t *testing.T) {
	started := make(chan context.Context, 1)
	instance := &streamInstance{
		addr: "127.0.0.1:7890",
		stream: func(ctx context.Context, _ func(backend.TrafficSample)) error {
			started <- ctx
			<-ctx.Done()
			return ctx.Err()
		},
	}
	session := startTrafficSession(t, instance)

	updates := session.WatchTraffic(context.Background())
	nextTrafficUpdate(t, updates) // waiting
	observed := <-started

	if err := session.Restart(context.Background(), "B"); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if observed.Err() == nil {
		t.Fatal("重启内核应当取消旧观察")
	}
	expectTrafficClosed(t, updates)
}

func TestSwitchingNodeLeavesTheTrafficObservationAlone(t *testing.T) {
	started := make(chan context.Context, 1)
	samples := make(chan backend.TrafficSample)
	instance := &streamInstance{addr: "127.0.0.1:7890"}
	instance.stream = func(ctx context.Context, emit func(backend.TrafficSample)) error {
		started <- ctx
		return sampleStream(samples)(ctx, emit)
	}
	session := startTrafficSession(t, instance)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := session.WatchTraffic(ctx)
	nextTrafficUpdate(t, updates) // waiting
	observed := <-started

	if err := session.Switch("B"); err != nil {
		t.Fatalf("Switch: %v", err)
	}
	if observed.Err() != nil {
		t.Fatal("切换节点不应取消实时流量观察")
	}

	want := backend.TrafficSample{UpRate: 7, DownRate: 8}
	samples <- want
	if got := nextTrafficUpdate(t, updates); got.State != TrafficLive || got.Sample != want {
		t.Fatalf("切换节点后读数应当继续，实际 %#v", got)
	}

	cancel()
	expectTrafficClosed(t, updates)
}

func TestLateUpdateFromACancelledObservationIsDropped(t *testing.T) {
	late := make(chan struct{})
	secondStarted := make(chan context.Context, 1)
	var calls atomic.Int32
	instance := &streamInstance{addr: "127.0.0.1:7890"}
	instance.stream = func(ctx context.Context, emit func(backend.TrafficSample)) error {
		if calls.Add(1) == 1 {
			// This stream deliberately ignores cancellation until a late sample
			// is pushed, modelling a straggler that arrives after the observation
			// was replaced.
			<-late
			emit(backend.TrafficSample{UpRate: 99})
			return nil
		}
		secondStarted <- ctx
		<-ctx.Done()
		return ctx.Err()
	}
	session := startTrafficSession(t, instance)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	old := session.WatchTraffic(ctx)
	nextTrafficUpdate(t, old) // old waiting

	fresh := session.WatchTraffic(ctx)
	nextTrafficUpdate(t, fresh) // fresh waiting
	<-secondStarted

	close(late)
	select {
	case update, ok := <-old:
		if ok {
			t.Fatalf("旧观察的迟到更新不应到达，实际 %#v", update)
		}
	case <-time.After(time.Second):
		t.Fatal("旧观察的更新流应当关闭")
	}
	select {
	case update, ok := <-fresh:
		t.Fatalf("新观察不应收到旧观察的更新，实际 %#v（open=%v）", update, ok)
	default:
	}
}
