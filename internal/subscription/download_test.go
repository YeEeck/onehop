package subscription

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testDownloadToken = "SECRET-TOKEN"

func TestDownloadPolicyDefaults(t *testing.T) {
	if DefaultDownloadTimeout != 20*time.Second {
		t.Fatalf("DefaultDownloadTimeout = %v, want 20s", DefaultDownloadTimeout)
	}
	if DefaultMaxDownloadBytes != 32<<20 {
		t.Fatalf("DefaultMaxDownloadBytes = %d, want 32 MiB", DefaultMaxDownloadBytes)
	}
}

func TestDownloadUsesFixedUserAgentAndReturnsRawBody(t *testing.T) {
	want := []byte("proxies:\n  - name: a # keep this comment\n")
	var method, userAgent atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method.Store(r.Method)
		userAgent.Store(r.Header.Get("User-Agent"))
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(want)
	}))
	defer srv.Close()

	got, err := Download(srv.URL+"/sub?token="+testDownloadToken, DownloadOptions{})
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("body = %q, want %q", got, want)
	}
	if method.Load() != http.MethodGet {
		t.Fatalf("method = %v, want GET", method.Load())
	}
	if userAgent.Load() != "clash.meta" {
		t.Fatalf("User-Agent = %v, want clash.meta", userAgent.Load())
	}
}

func TestDownloadRejectsNon2xxWithoutLeakingBodyOrURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "SECRET-RESPONSE-BODY")
	}))
	defer srv.Close()

	_, err := Download(srv.URL+"/sub?token="+testDownloadToken, DownloadOptions{})
	if err == nil {
		t.Fatal("非 2xx 响应应当失败")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Fatalf("错误应当包含状态码: %v", err)
	}
	assertNoDownloadLeak(t, err, "SECRET-RESPONSE-BODY", testDownloadToken, "token=", srv.URL)
}

func TestDownloadEnforcesMaxBytes(t *testing.T) {
	body := []byte("0123456789")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	got, err := Download(srv.URL+"/sub", DownloadOptions{MaxBytes: int64(len(body))})
	if err != nil {
		t.Fatalf("恰好达到上限时应当成功: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("body = %q, want %q", got, body)
	}

	_, err = Download(srv.URL+"/sub?token="+testDownloadToken, DownloadOptions{MaxBytes: int64(len(body) - 1)})
	if err == nil {
		t.Fatal("超过上限的响应应当失败")
	}
	if !strings.Contains(err.Error(), "上限") {
		t.Fatalf("错误应当说明超过上限: %v", err)
	}
	assertNoDownloadLeak(t, err, string(body), testDownloadToken, "token=")
}

func TestDownloadTimesOutWithoutRetrying(t *testing.T) {
	var hits atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() {
		close(release)
		srv.Close()
	}()

	client := &http.Client{Timeout: 200 * time.Millisecond}
	_, err := Download(srv.URL+"/slow?token="+testDownloadToken, DownloadOptions{HTTPClient: client})
	if err == nil {
		t.Fatal("超时应当失败")
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("请求次数 = %d, want 1（不重试）", got)
	}
	assertNoDownloadLeak(t, err, testDownloadToken, "token=", srv.URL)
}

func TestDownloadDoesNotRetryServerError(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "SECRET-RESPONSE-BODY", http.StatusInternalServerError)
	}))
	defer srv.Close()

	_, err := Download(srv.URL+"/sub?token="+testDownloadToken, DownloadOptions{})
	if err == nil {
		t.Fatal("500 应当失败")
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("请求次数 = %d, want 1（不重试）", got)
	}
	assertNoDownloadLeak(t, err, "SECRET-RESPONSE-BODY", testDownloadToken, "token=")
}

func TestDownloadScrubsURLFromTransportErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		conn, _, err := hj.Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer srv.Close()

	_, err := Download(srv.URL+"/sub?token="+testDownloadToken, DownloadOptions{})
	if err == nil {
		t.Fatal("连接被关闭时应当失败")
	}
	assertNoDownloadLeak(t, err, testDownloadToken, "token=", srv.URL)
}

func TestDownloadRejectsInvalidURLWithoutEchoingIt(t *testing.T) {
	for _, rawURL := range []string{
		"://bad?token=" + testDownloadToken,
		"ftp://example.invalid/file?token=" + testDownloadToken,
		"http://",
		"http://:8080/sub?token=" + testDownloadToken,
	} {
		_, err := Download(rawURL, DownloadOptions{})
		if err == nil {
			t.Fatalf("%q 应当被拒绝", rawURL)
		}
		assertNoDownloadLeak(t, err, testDownloadToken, "token=")
	}
}

func TestDownloadFollowsAtMostTenRedirects(t *testing.T) {
	t.Run("10 redirects allowed", func(t *testing.T) {
		srv, hits := newDownloadRedirectServer(t, 10)
		defer srv.Close()

		got, err := Download(srv.URL+"/hop?n=0", DownloadOptions{})
		if err != nil {
			t.Fatalf("10 跳重定向应当成功: %v", err)
		}
		if string(got) != "arrived" {
			t.Fatalf("body = %q, want arrived", got)
		}
		if got := hits.Load(); got != 11 {
			t.Fatalf("请求次数 = %d, want 11（初始请求 + 10 跳）", got)
		}
	})

	t.Run("11th redirect rejected before target", func(t *testing.T) {
		srv, hits := newDownloadRedirectServer(t, 11)
		defer srv.Close()

		_, err := Download(srv.URL+"/hop?n=0&token="+testDownloadToken, DownloadOptions{})
		if err == nil {
			t.Fatal("超过 10 跳重定向应当失败")
		}
		if got := hits.Load(); got != 11 {
			t.Fatalf("请求次数 = %d, want 11（不应请求第 11 跳目标）", got)
		}
		assertNoDownloadLeak(t, err, testDownloadToken, "token=", srv.URL)
	})

	t.Run("injected client cannot raise redirect limit", func(t *testing.T) {
		srv, hits := newDownloadRedirectServer(t, 11)
		defer srv.Close()

		client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return nil
		}}
		_, err := Download(srv.URL+"/hop?n=0", DownloadOptions{HTTPClient: client})
		if err == nil {
			t.Fatal("注入客户端也不能突破 10 跳上限")
		}
		if got := hits.Load(); got != 11 {
			t.Fatalf("请求次数 = %d, want 11", got)
		}
	})
}

func TestDownloadRejectsHTTPSDowngradeBeforeRequestingTarget(t *testing.T) {
	var downgradedHits atomic.Int32
	downgraded := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downgradedHits.Add(1)
		_, _ = io.WriteString(w, "SECRET-DOWNGRADED-BODY")
	}))
	defer downgraded.Close()

	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, downgraded.URL+"/sub?token="+testDownloadToken, http.StatusFound)
	}))
	defer secure.Close()

	// A permissive injected redirect policy must not bypass the downgrade rule.
	client := secure.Client()
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return nil
	}

	_, err := Download(secure.URL+"/sub?token="+testDownloadToken, DownloadOptions{HTTPClient: client})
	if err == nil {
		t.Fatal("HTTPS 到 HTTP 的降级重定向应当失败")
	}
	if got := downgradedHits.Load(); got != 0 {
		t.Fatalf("降级目标被请求了 %d 次，应当为 0", got)
	}
	if !strings.Contains(err.Error(), "HTTPS") || !strings.Contains(err.Error(), "HTTP") {
		t.Fatalf("错误应当说明拒绝了 HTTPS 到 HTTP 的降级: %v", err)
	}
	assertNoDownloadLeak(t, err, testDownloadToken, "token=", secure.URL, downgraded.URL, "SECRET-DOWNGRADED-BODY")
}

func TestDownloadAllowsHTTPToHTTPSRedirect(t *testing.T) {
	var secureHits, plainHits atomic.Int32
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secureHits.Add(1)
		_, _ = io.WriteString(w, "upgraded")
	}))
	defer secure.Close()

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainHits.Add(1)
		http.Redirect(w, r, secure.URL+"/sub?token="+testDownloadToken, http.StatusFound)
	}))
	defer plain.Close()

	got, err := Download(plain.URL+"/sub?token="+testDownloadToken, DownloadOptions{HTTPClient: secure.Client()})
	if err != nil {
		t.Fatalf("HTTP 到 HTTPS 的重定向应当成功: %v", err)
	}
	if string(got) != "upgraded" {
		t.Fatalf("body = %q, want upgraded", got)
	}
	if plainHits.Load() != 1 || secureHits.Load() != 1 {
		t.Fatalf("请求次数 plain=%d secure=%d, want 1/1", plainHits.Load(), secureHits.Load())
	}
}

func TestDownloadRejectsUntrustedTLSCertificateWithoutLeakingURL(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "should not be read")
	}))
	defer srv.Close()

	_, err := Download(srv.URL+"/sub?token="+testDownloadToken, DownloadOptions{})
	if err == nil {
		t.Fatal("默认客户端应当拒绝不受信任的 TLS 证书")
	}
	assertNoDownloadLeak(t, err, testDownloadToken, "token=", srv.URL)
}

func TestDownloadSanitizesInjectedRedirectPolicyErrors(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/next" {
			_, _ = io.WriteString(w, "arrived")
			return
		}
		http.Redirect(w, r, "/next?token="+testDownloadToken, http.StatusFound)
	}))
	defer srv.Close()

	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return fmt.Errorf("refusing redirect to %s", req.URL.String())
	}}
	_, err := Download(srv.URL+"/sub?token="+testDownloadToken, DownloadOptions{HTTPClient: client})
	if err == nil {
		t.Fatal("自定义重定向策略拒绝时应当失败")
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("请求次数 = %d, want 1", got)
	}
	assertNoDownloadLeak(t, err, testDownloadToken, "token=", srv.URL)
}

func TestDownloadSanitizesMalformedRedirectLocation(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Location", "http://%zz/?token="+testDownloadToken)
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()

	_, err := Download(srv.URL+"/sub?token="+testDownloadToken, DownloadOptions{})
	if err == nil {
		t.Fatal("无法解析的重定向目标应当失败")
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("请求次数 = %d, want 1", got)
	}
	assertNoDownloadLeak(t, err, testDownloadToken, "token=", srv.URL)
}

func TestDownloadRejectsUnsupportedRedirectScheme(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "ftp://example.invalid/sub?token="+testDownloadToken)
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()

	_, err := Download(srv.URL+"/sub?token="+testDownloadToken, DownloadOptions{})
	if err == nil {
		t.Fatal("非 http(s) 的重定向目标应当失败")
	}
	assertNoDownloadLeak(t, err, testDownloadToken, "token=", srv.URL, "example.invalid")
}

func newDownloadRedirectServer(t *testing.T, redirects int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if got := r.Header.Get("User-Agent"); got != "clash.meta" {
			t.Errorf("重定向请求的 User-Agent = %q, want clash.meta", got)
		}
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		if n < redirects {
			http.Redirect(w, r, fmt.Sprintf("/hop?n=%d", n+1), http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "arrived")
	}))
	return srv, &hits
}

func assertNoDownloadLeak(t *testing.T, err error, leaks ...string) {
	t.Helper()
	msg := err.Error()
	for _, leak := range leaks {
		if leak != "" && strings.Contains(msg, leak) {
			t.Fatalf("错误泄漏了 %q: %v", leak, err)
		}
	}
}
