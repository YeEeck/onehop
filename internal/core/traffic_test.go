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
}

func (i *streamInstance) ProxyAddr() string   { return i.addr }
func (i *streamInstance) Select(string) error { return nil }
func (i *streamInstance) Stop(context.Context) error {
	i.stops++
	return nil
}

func (i *streamInstance) WatchTraffic(ctx context.Context, emit func(backend.TrafficSample)) error {
	if i.stream == nil {
		return nil
	}
	return i.stream(ctx, emit)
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
		UpTotal: 300, DownTotal: 400,
		HasUpTotal: true, HasDownTotal: true,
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
		addr: "127.0.0.1:7890",
		stream: func(context.Context, func(backend.TrafficSample)) error {
			return errors.New("control API closed")
		},
	}
	session := startTrafficSession(t, instance)

	updates := session.WatchTraffic(context.Background())
	if got := nextTrafficUpdate(t, updates); got.State != TrafficWaiting {
		t.Fatalf("开始观察应当先进入 等待，实际 %v", got.State)
	}
	got := nextTrafficUpdate(t, updates)
	if got.State != TrafficUnavailable {
		t.Fatalf("拿到任何样本前流就失败应当得到 不可用，实际 %v", got.State)
	}
	expectTrafficClosed(t, updates)
}

func TestWatchTrafficKeepsTheLastSampleWhenTheStreamEndsAfterASample(t *testing.T) {
	samples := make(chan backend.TrafficSample, 1)
	want := backend.TrafficSample{UpRate: 5, DownRate: 6}
	samples <- want
	close(samples)
	session := startTrafficSession(t, &streamInstance{addr: "127.0.0.1:7890", stream: sampleStream(samples)})

	updates := session.WatchTraffic(context.Background())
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
	expectTrafficClosed(t, updates)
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
