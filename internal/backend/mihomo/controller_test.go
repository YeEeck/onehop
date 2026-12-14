package mihomo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"onehop/internal/backend"
)

// The core can measure 经节点延迟. A backend without the capability is equally
// valid, so this stays a compile-time check rather than a requirement.
var _ backend.Relay = (*instance)(nil)

const (
	// testNode carries the characters that would break a naive path join: a node
	// name is one path segment, whatever it contains.
	testNode   = "香港 01 / #%"
	testTarget = "https://example.com/generate_204"
)

// requestLog collects what the fake core received, from a handler goroutine.
type requestLog struct {
	mu       sync.Mutex
	requests []*http.Request
}

func (l *requestLog) add(r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = append(l.requests, r)
}

func (l *requestLog) all() []*http.Request {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.requests
}

// newTestController starts a server that plays the core's control API and returns
// a controller pointed at it, together with the log of requests it answered.
func newTestController(t *testing.T, handler http.HandlerFunc) (*controller, *requestLog) {
	t.Helper()

	log := &requestLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		handler(w, r)
	}))
	t.Cleanup(server.Close)

	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("无法解析测试服务器地址: %v", err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("测试服务器端口不是数字: %v", err)
	}
	return newController(port, "test-secret"), log
}

// coreReply is a handler that answers exactly like the core would.
func coreReply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func TestMeasureDelayAsksTheCoreForTheRightProbe(t *testing.T) {
	control, log := newTestController(t, coreReply(http.StatusOK, `{"delay":123}`))

	latency, err := control.measureDelay(context.Background(), testNode, testTarget, 5*time.Second)
	if err != nil {
		t.Fatalf("measureDelay: %v", err)
	}
	if latency != 123*time.Millisecond {
		t.Fatalf("经节点延迟 = %v, want 123ms", latency)
	}

	requests := log.all()
	if len(requests) != 1 {
		t.Fatalf("应当只发出一次请求，实际 %d", len(requests))
	}
	got := requests[0]
	if got.Method != http.MethodGet {
		t.Errorf("方法 = %s, want GET", got.Method)
	}
	if want := "/proxies/" + url.PathEscape(testNode) + "/delay"; got.URL.EscapedPath() != want {
		t.Errorf("路径 = %q, want %q", got.URL.EscapedPath(), want)
	}
	query := got.URL.Query()
	if got := query.Get("url"); got != testTarget {
		t.Errorf("url = %q, want %q", got, testTarget)
	}
	if got := query.Get("timeout"); got != "5000" {
		t.Errorf("timeout = %q, want 5000", got)
	}
	if _, ok := query["expected"]; ok {
		t.Error("不应带 expected 参数：任何状态码都该算成功")
	}
	if got := got.Header.Get("Authorization"); got != "Bearer test-secret" {
		t.Errorf("Authorization = %q, want Bearer test-secret", got)
	}
}

func TestMeasureDelayMapsCoreResponses(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		want    time.Duration
		wantErr string
	}{
		{"成功", http.StatusOK, `{"delay":123}`, 123 * time.Millisecond, ""},
		{"超时", http.StatusGatewayTimeout, "", 0, "超时"},
		{"连接失败", http.StatusServiceUnavailable, "", 0, "连接失败"},
		{"未知节点", http.StatusNotFound, "", 0, "节点未在内核中注册"},
		{"内核原文", http.StatusServiceUnavailable, `{"message":"tunnel refused"}`, 0, "tunnel refused"},
		{"参数被拒", http.StatusBadRequest, "", 0, "内核拒绝了延迟请求的参数"},
		{"响应体损坏", http.StatusOK, `{"delay":"soon"}`, 0, "无法解析"},
		{"空响应体", http.StatusOK, "", 0, "无法解析"},
		{"延迟为零", http.StatusOK, `{"delay":0}`, 0, "无法解析"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			control, _ := newTestController(t, coreReply(tc.status, tc.body))

			latency, err := control.measureDelay(context.Background(), "A", testTarget, time.Second)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("measureDelay: %v", err)
				}
				if latency != tc.want {
					t.Fatalf("延迟 = %v, want %v", latency, tc.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("HTTP %d 应当报错", tc.status)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("错误 = %q, want 含 %q", err, tc.wantErr)
			}
			if latency != 0 {
				t.Errorf("失败时不应留下耗时，实际 %v", latency)
			}
		})
	}
}

func TestMeasureDelayClampsTheTimeoutToWhatTheCoreCanParse(t *testing.T) {
	control, log := newTestController(t, coreReply(http.StatusOK, `{"delay":1}`))

	// The core reads this parameter as a 16-bit signed integer, so a minute of
	// budget has to become the largest value it accepts instead of a 400.
	if _, err := control.measureDelay(context.Background(), "A", testTarget, time.Minute); err != nil {
		t.Fatalf("measureDelay: %v", err)
	}
	if got := log.all()[0].URL.Query().Get("timeout"); got != "32767" {
		t.Fatalf("timeout = %q, want 32767（内核能解析的上限）", got)
	}
}

func TestDelayClientOutlivesTheProbeBudget(t *testing.T) {
	// The controller's shared client gives up after five seconds — the same as the
	// default probe budget. That race would report a slow core as a client
	// timeout, so each probe gets a client derived from its own budget.
	for _, budget := range []time.Duration{300 * time.Millisecond, 5 * time.Second, 30 * time.Second} {
		if got := delayClient(budget).Timeout; got <= budget {
			t.Errorf("预算 %v 时 HTTP 超时只有 %v，会先于内核超时", budget, got)
		}
	}
}

func TestMeasureDelayWaitsForASlowCorePastTheProbeBudget(t *testing.T) {
	control, _ := newTestController(t, func(w http.ResponseWriter, _ *http.Request) {
		// The core owns the deadline: answering a little after the requested budget
		// is a slow core, not a client-side timeout.
		time.Sleep(150 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"delay":150}`))
	})

	latency, err := control.measureDelay(context.Background(), "A", testTarget, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("内核慢一点时不应被 HTTP 层打断: %v", err)
	}
	if latency != 150*time.Millisecond {
		t.Fatalf("延迟 = %v, want 150ms", latency)
	}
}

func TestMeasureDelayHonoursCancelledContext(t *testing.T) {
	control, log := newTestController(t, coreReply(http.StatusOK, `{"delay":1}`))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := control.measureDelay(ctx, "A", testTarget, time.Second); err == nil {
		t.Fatal("context 已取消时应当报错")
	}
	if requests := log.all(); len(requests) != 0 {
		t.Errorf("context 已取消时不应真的发出请求，实际 %d 次", len(requests))
	}
}
