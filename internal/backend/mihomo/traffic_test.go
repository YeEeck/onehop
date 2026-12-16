package mihomo

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"onehop/internal/backend"
)

// The core streams 实时流量. A backend without the capability is equally valid,
// so this stays a compile-time check rather than a requirement.
var _ backend.Traffic = (*instance)(nil)

const (
	trafficFullSample = `{"up":100,"down":200,"upTotal":300,"downTotal":400}`
	trafficRatesOnly  = `{"up":1,"down":2}`
)

// trafficLines plays a /traffic response: it writes each line, flushing after
// every one, and then returns so the client sees the server close the stream.
func trafficLines(lines ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		flusher, _ := w.(http.Flusher)
		for _, line := range lines {
			_, _ = io.WriteString(w, line+"\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func TestTrafficStreamReadsSamplesFromTheControlAPI(t *testing.T) {
	control, log := newTestController(t, trafficLines(trafficFullSample, trafficRatesOnly))

	var samples []backend.TrafficSample
	if err := control.watchTraffic(context.Background(), func(sample backend.TrafficSample) {
		samples = append(samples, sample)
	}); err != nil {
		t.Fatalf("watchTraffic: %v", err)
	}
	if len(samples) != 2 {
		t.Fatalf("应当读到 2 个样本，实际 %d: %#v", len(samples), samples)
	}

	first := samples[0]
	if first.UpRate != 100 || first.DownRate != 200 {
		t.Errorf("流量速率 = %d/%d, want 100/200", first.UpRate, first.DownRate)
	}
	if !first.UpTotal.Reported || !first.DownTotal.Reported || first.UpTotal.Bytes != 300 || first.DownTotal.Bytes != 400 {
		t.Errorf("累计流量 = %d/%d（有值 %v/%v），want 300/400 且有值",
			first.UpTotal.Bytes, first.DownTotal.Bytes, first.UpTotal.Reported, first.DownTotal.Reported)
	}

	second := samples[1]
	if second.UpRate != 1 || second.DownRate != 2 {
		t.Errorf("第二个样本速率 = %d/%d, want 1/2", second.UpRate, second.DownRate)
	}
	if second.UpTotal.Reported || second.DownTotal.Reported {
		t.Errorf("缺少累计字段时不应标记为有值: %#v", second)
	}

	requests := log.all()
	if len(requests) != 1 {
		t.Fatalf("应当只发出一次请求，实际 %d", len(requests))
	}
	got := requests[0]
	if got.Method != http.MethodGet {
		t.Errorf("方法 = %s, want GET", got.Method)
	}
	if got.URL.Path != "/traffic" {
		t.Errorf("路径 = %q, want /traffic", got.URL.Path)
	}
	if got.URL.RawQuery != "" {
		t.Errorf("流量流不应带查询参数，实际 %q", got.URL.RawQuery)
	}
	if auth := got.Header.Get("Authorization"); auth != "Bearer test-secret" {
		t.Errorf("Authorization = %q, want Bearer test-secret", auth)
	}
	if upgrade := got.Header.Get("Upgrade"); upgrade != "" {
		t.Errorf("流量流不应请求 Upgrade，实际 %q", upgrade)
	}
}

func TestTrafficStreamKeepsMissingTotalsApartFromZero(t *testing.T) {
	control, _ := newTestController(t, trafficLines(
		`{"up":5,"down":6}`,
		`{"up":7,"down":8,"downTotal":9}`,
		`{"up":0,"down":0,"upTotal":0,"downTotal":0}`,
	))

	var samples []backend.TrafficSample
	if err := control.watchTraffic(context.Background(), func(sample backend.TrafficSample) {
		samples = append(samples, sample)
	}); err != nil {
		t.Fatalf("watchTraffic: %v", err)
	}
	if len(samples) != 3 {
		t.Fatalf("应当读到 3 个样本，实际 %d", len(samples))
	}

	if samples[0].UpTotal.Reported || samples[0].DownTotal.Reported {
		t.Errorf("两个累计字段都缺失时不应标记有值: %#v", samples[0])
	}
	if samples[1].UpTotal.Reported {
		t.Errorf("只缺上行累计时不应标记上行有值: %#v", samples[1])
	}
	if !samples[1].DownTotal.Reported || samples[1].DownTotal.Bytes != 9 {
		t.Errorf("下行累计应保留，实际 %#v", samples[1])
	}
	if !samples[2].UpTotal.Reported || !samples[2].DownTotal.Reported ||
		samples[2].UpTotal.Bytes != 0 || samples[2].DownTotal.Bytes != 0 {
		t.Errorf("真实的 0 累计是合法读数，实际 %#v", samples[2])
	}
	if samples[2].UpRate != 0 || samples[2].DownRate != 0 {
		t.Errorf("0 流量速率是合法读数，实际 %#v", samples[2])
	}
}

func TestTrafficStreamRejectsMalformedSamples(t *testing.T) {
	cases := []struct {
		name string
		line string
	}{
		{"缺少上行速率", `{"down":1}`},
		{"缺少下行速率", `{"up":1}`},
		{"速率类型错误", `{"up":"1","down":2}`},
		{"累计类型错误", `{"up":1,"down":2,"upTotal":"3"}`},
		{"JSON 损坏", `{`},
		{"负数", `{"up":-1,"down":2}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A valid sample follows the broken one: a broken sample must end the
			// whole stream, not quietly turn into 0 and let the next one through.
			control, _ := newTestController(t, trafficLines(tc.line, trafficRatesOnly))

			var samples []backend.TrafficSample
			err := control.watchTraffic(context.Background(), func(sample backend.TrafficSample) {
				samples = append(samples, sample)
			})
			if err == nil {
				t.Fatal("损坏的样本应当让流失败")
			}
			if len(samples) != 0 {
				t.Fatalf("损坏样本及其后续都不应被交付，实际 %#v", samples)
			}
		})
	}
}

func TestTrafficStreamFailsOnANonOKResponse(t *testing.T) {
	control, _ := newTestController(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})

	if err := control.watchTraffic(context.Background(), func(backend.TrafficSample) {}); err == nil {
		t.Fatal("非 200 响应应当让流失败")
	}
}

func TestTrafficStreamFailsOnAReadError(t *testing.T) {
	control, _ := newTestController(t, func(w http.ResponseWriter, _ *http.Request) {
		// Promise a longer body than the handler writes: the connection closes
		// with the body still incomplete, which surfaces as a read error.
		w.Header().Set("Content-Length", "4096")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, trafficFullSample+"\n")
	})

	var samples []backend.TrafficSample
	err := control.watchTraffic(context.Background(), func(sample backend.TrafficSample) {
		samples = append(samples, sample)
	})
	if err == nil {
		t.Fatal("读取中断应当让流失败")
	}
	if len(samples) != 1 {
		t.Fatalf("完整到达的样本应当先交付，实际 %#v", samples)
	}
}

func TestTrafficStreamStopsWhenTheContextIsCancelled(t *testing.T) {
	started := make(chan struct{})
	gone := make(chan struct{})
	control, _ := newTestController(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, trafficFullSample+"\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		close(started)
		<-r.Context().Done()
		close(gone)
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	samples := make(chan backend.TrafficSample, 1)
	done := make(chan error, 1)
	go func() {
		done <- control.watchTraffic(ctx, func(sample backend.TrafficSample) {
			samples <- sample
		})
	}()

	<-started
	<-samples
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("context 取消后流应当停止")
	}
	select {
	case <-gone:
	case <-time.After(2 * time.Second):
		t.Fatal("context 取消应当终止对内核的请求")
	}
}

func TestTrafficStreamOutlivesTheSharedRequestTimeout(t *testing.T) {
	if timeout := trafficClient().Timeout; timeout != 0 {
		t.Fatalf("流量流客户端不应有整体超时，实际 %v", timeout)
	}

	control, _ := newTestController(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, trafficFullSample+"\n")
		if flusher != nil {
			flusher.Flush()
		}
		// The shared request client gives up after five seconds; make that
		// budget tiny so the point can be tested without waiting five seconds.
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(w, trafficRatesOnly+"\n")
		if flusher != nil {
			flusher.Flush()
		}
	})
	control.client = &http.Client{Timeout: 10 * time.Millisecond}

	var samples []backend.TrafficSample
	if err := control.watchTraffic(context.Background(), func(sample backend.TrafficSample) {
		samples = append(samples, sample)
	}); err != nil {
		t.Fatalf("流量流不应被普通请求的超时截断: %v", err)
	}
	if len(samples) != 2 {
		t.Fatalf("超时之后到达的样本也应当读到，实际 %d 个", len(samples))
	}
}

// manualTrafficClock is the wait seam for the three-second silence window: the
// test hands the reader timers it fires by hand, so no test waits three seconds
// of wall time.
type manualTrafficClock struct {
	mu        sync.Mutex
	requested []time.Duration
	calls     chan chan time.Time
}

func newManualTrafficClock() *manualTrafficClock {
	return &manualTrafficClock{calls: make(chan chan time.Time, 16)}
}

func (c *manualTrafficClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.requested = append(c.requested, d)
	c.mu.Unlock()
	timer := make(chan time.Time, 1)
	c.calls <- timer
	return timer
}

func (c *manualTrafficClock) durations() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.requested...)
}

func TestTrafficStreamEndsAfterThreeSecondsBeforeTheResponseHeaders(t *testing.T) {
	started := make(chan struct{})
	requestGone := make(chan struct{})
	control, _ := newTestController(t, func(_ http.ResponseWriter, r *http.Request) {
		// Accept the connection and send no response headers at all: the
		// silence window is the only thing that can end this stream.
		close(started)
		<-r.Context().Done()
		close(requestGone)
	})
	clock := newManualTrafficClock()
	control.clock = clock

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	samples := make(chan backend.TrafficSample, 1)
	done := make(chan error, 1)
	go func() {
		done <- control.watchTraffic(ctx, func(sample backend.TrafficSample) {
			samples <- sample
		})
	}()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("请求没有到达控制接口")
	}

	var timer chan time.Time
	select {
	case timer = <-clock.calls:
	case <-time.After(time.Second):
		t.Fatal("等待响应头期间也应当开始 3 秒静默计时")
	}
	timer <- time.Now()

	select {
	case err := <-done:
		if !errors.Is(err, errTrafficSilence) {
			t.Fatalf("等待响应头期间静默应返回 errTrafficSilence，实际 %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("静默计时触发后流应当结束，不应一直等响应头")
	}
	select {
	case <-requestGone:
	case <-time.After(time.Second):
		t.Fatal("静默判定后应当取消对内核的请求")
	}
	select {
	case sample := <-samples:
		t.Fatalf("等待响应头期间不应交付样本，实际 %#v", sample)
	default:
	}
}

func TestTrafficStreamStopsWhenContextIsCancelledBeforeTheResponseHeaders(t *testing.T) {
	started := make(chan struct{})
	requestGone := make(chan struct{})
	control, _ := newTestController(t, func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(requestGone)
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- control.watchTraffic(ctx, func(backend.TrafficSample) {})
	}()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("请求没有到达控制接口")
	}
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("等待响应头时取消应返回 context.Canceled，实际 %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("context 取消后流应当立即停止")
	}
	select {
	case <-requestGone:
	case <-time.After(time.Second):
		t.Fatal("context 取消应当终止对内核的请求")
	}
}

func TestTrafficStreamEndsAfterThreeSecondsOfSilence(t *testing.T) {
	control, _ := newTestController(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, trafficFullSample+"\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		// The connection stays open: only the silence window may end the stream.
		<-r.Context().Done()
	})
	clock := newManualTrafficClock()
	control.clock = clock

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	samples := make(chan backend.TrafficSample, 1)
	done := make(chan error, 1)
	go func() {
		done <- control.watchTraffic(ctx, func(sample backend.TrafficSample) {
			samples <- sample
		})
	}()

	// The first timer is the one armed before the sample arrives.
	<-clock.calls
	select {
	case <-samples:
	case <-time.After(time.Second):
		t.Fatal("没有收到样本")
	}
	// The sample re-arms the window; let three silent seconds pass on the
	// controllable clock instead of really waiting.
	silence := <-clock.calls
	silence <- time.Now()

	select {
	case err := <-done:
		if !errors.Is(err, errTrafficSilence) {
			t.Fatalf("静默后应返回 errTrafficSilence，实际 %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("静默计时器触发后流应当结束，不应等待连接断开")
	}
	for _, duration := range clock.durations() {
		if duration != trafficSilence {
			t.Errorf("静默窗口 = %v, want %v", duration, trafficSilence)
		}
	}
}
