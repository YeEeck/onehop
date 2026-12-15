package subscription

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFileProviderResolvesRelativeToSubscription(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "sub.yaml")
	provider := filepath.Join(dir, "nodes.yaml")

	if err := os.WriteFile(provider, []byte(`
proxies:
  - name: rel-node
    type: ss
    server: 198.51.100.7
    port: 8388
    cipher: aes-128-gcm
    password: pw
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(main, []byte(`
proxy-providers:
  local:
    type: file
    path: ./nodes.yaml
`), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := LoadFile(main, ParseOptions{})
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if len(res.Nodes) != 1 || res.Nodes[0].Name != "rel-node" {
		t.Fatalf("unexpected nodes: %#v", res.Nodes)
	}
}

func TestHTTPProviderDownloadsAndAppliesOverride(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != "clash.meta" {
			t.Errorf("User-Agent = %q, want clash.meta", got)
		}
		w.Header().Set("Content-Type", "text/yaml")
		_, _ = w.Write([]byte(`
proxies:
  - name: remote-a
    type: ss
    server: 198.51.100.8
    port: 8388
    cipher: aes-128-gcm
    password: pw
`))
	}))
	defer srv.Close()

	doc := "proxy-providers:\n  remote:\n    type: http\n    url: " + srv.URL + "/sub?token=SECRET-TOKEN\n    override:\n      additional-prefix: \"<\"\n      additional-suffix: \">\"\n      udp: true\n"
	res, err := ParseBytes([]byte(doc), ParseOptions{FetchProviders: true})
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if len(res.Nodes) != 1 {
		t.Fatalf("expected 1 node, got %#v", res.Nodes)
	}
	node := res.Nodes[0]
	if node.Name != "<remote-a>" {
		t.Fatalf("override 前缀/后缀未生效: %q", node.Name)
	}
	if node.Raw["udp"] != true {
		t.Fatalf("override 的额外字段未透传: %#v", node.Raw)
	}
}

func TestHTTPProviderErrorDoesNotLeakURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusUnauthorized)
	}))
	defer srv.Close()

	doc := "proxy-providers:\n  remote:\n    type: http\n    url: " + srv.URL + "/sub?token=SECRET-TOKEN\n"
	res, err := ParseBytes([]byte(doc), ParseOptions{FetchProviders: true})
	if err == nil {
		t.Fatal("全部 provider 失败时应当报错")
	}
	if strings.Contains(err.Error(), "SECRET-TOKEN") || strings.Contains(err.Error(), "token=") {
		t.Fatalf("错误泄漏了 token: %v", err)
	}
	for _, warning := range res.Warnings {
		if strings.Contains(warning, "SECRET-TOKEN") || strings.Contains(warning, "token=") {
			t.Fatalf("warning 泄漏了 token: %q", warning)
		}
	}
}

func TestHTTPProviderFailureWarningHidesToken(t *testing.T) {
	// A server that immediately closes the connection exercises the transport
	// error path, whose *url.Error would otherwise carry the token.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Skip("hijack unsupported")
		}
		conn, _, err := hj.Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer srv.Close()

	doc := "proxy-providers:\n  good:\n    type: inline\n    payload:\n      - name: keep\n        type: ss\n        server: 1.2.3.4\n        port: 8388\n        cipher: aes-128-gcm\n        password: pw\n  remote:\n    type: http\n    url: " + srv.URL + "/sub?token=SECRET-TOKEN\n"
	res, err := ParseBytes([]byte(doc), ParseOptions{FetchProviders: true})
	if err != nil {
		t.Fatalf("inline provider 应当成功: %v", err)
	}
	for _, warning := range res.Warnings {
		if strings.Contains(warning, "SECRET-TOKEN") {
			t.Fatalf("warning 泄漏了 token: %q", warning)
		}
	}
}

func TestProviderCycleIsDetected(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "sub.yaml")
	// A file provider that points back at the main subscription.
	if err := os.WriteFile(main, []byte(`
proxies:
  - name: keep
    type: ss
    server: 198.51.100.9
    port: 8388
    cipher: aes-128-gcm
    password: pw
proxy-providers:
  loop:
    type: file
    path: ./sub.yaml
`), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := LoadFile(main, ParseOptions{MaxDepth: 4})
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	var cycled bool
	for _, warning := range res.Warnings {
		if strings.Contains(warning, "循环引用") {
			cycled = true
		}
	}
	if !cycled {
		t.Fatalf("应当检测到循环引用: %#v", res.Warnings)
	}
}

func TestHTTPProviderRejectsHTTPSDowngrade(t *testing.T) {
	var downgradedHits atomic.Int32
	downgraded := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downgradedHits.Add(1)
		_, _ = w.Write([]byte("" +
			"proxies:\n" +
			"  - name: leaked\n" +
			"    type: ss\n" +
			"    server: 198.51.100.11\n" +
			"    port: 8388\n" +
			"    cipher: aes-128-gcm\n" +
			"    password: pw\n"))
	}))
	defer downgraded.Close()

	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, downgraded.URL+"/sub?token=SECRET-TOKEN", http.StatusFound)
	}))
	defer secure.Close()

	doc := "" +
		"proxies:\n" +
		"  - name: keep\n" +
		"    type: ss\n" +
		"    server: 198.51.100.12\n" +
		"    port: 8388\n" +
		"    cipher: aes-128-gcm\n" +
		"    password: pw\n" +
		"proxy-providers:\n" +
		"  remote:\n" +
		"    type: https\n" +
		"    url: " + secure.URL + "/sub?token=SECRET-TOKEN\n"
	res, err := ParseBytes([]byte(doc), ParseOptions{FetchProviders: true, HTTPClient: secure.Client()})
	if err != nil {
		t.Fatalf("本地节点应当保留: %v", err)
	}
	if got := downgradedHits.Load(); got != 0 {
		t.Fatalf("降级后的 HTTP 目标被请求了 %d 次，应当为 0", got)
	}
	var sawDowngrade bool
	for _, warning := range res.Warnings {
		if strings.Contains(warning, "SECRET-TOKEN") || strings.Contains(warning, "token=") {
			t.Fatalf("warning 泄漏了 token: %q", warning)
		}
		if strings.Contains(warning, "HTTPS") && strings.Contains(warning, "HTTP") {
			sawDowngrade = true
		}
	}
	if !sawDowngrade {
		t.Fatalf("应当对 HTTPS 到 HTTP 的降级给出 warning: %#v", res.Warnings)
	}
	if len(res.Nodes) != 1 || res.Nodes[0].Name != "keep" {
		t.Fatalf("只应保留本地节点，实际: %#v", res.Nodes)
	}
}

func TestHTTPProviderAllowsHTTPToHTTPSRedirect(t *testing.T) {
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("" +
			"proxies:\n" +
			"  - name: upgraded\n" +
			"    type: ss\n" +
			"    server: 198.51.100.13\n" +
			"    port: 8388\n" +
			"    cipher: aes-128-gcm\n" +
			"    password: pw\n"))
	}))
	defer secure.Close()

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, secure.URL+"/sub?token=SECRET-TOKEN", http.StatusFound)
	}))
	defer plain.Close()

	doc := "" +
		"proxy-providers:\n" +
		"  remote:\n" +
		"    type: http\n" +
		"    url: " + plain.URL + "/sub?token=SECRET-TOKEN\n"
	res, err := ParseBytes([]byte(doc), ParseOptions{FetchProviders: true, HTTPClient: secure.Client()})
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if len(res.Nodes) != 1 || res.Nodes[0].Name != "upgraded" {
		t.Fatalf("HTTP 到 HTTPS 重定向后的 provider 应当正常工作: %#v", res.Nodes)
	}
	for _, warning := range res.Warnings {
		if strings.Contains(warning, "SECRET-TOKEN") || strings.Contains(warning, "token=") {
			t.Fatalf("warning 泄漏了 token: %q", warning)
		}
	}
}

func TestHTTPProviderFailureKeepsLegacyWording(t *testing.T) {
	unauthorized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusUnauthorized)
	}))
	defer unauthorized.Close()

	cases := []struct {
		name string
		url  string
		want string
	}{
		{
			name: "non-2xx",
			url:  unauthorized.URL + "/sub?token=SECRET-TOKEN",
			want: "proxy-providers[remote]: 下载 provider 失败: HTTP 401",
		},
		{
			name: "malformed URL",
			url:  `"://bad?token=SECRET-TOKEN"`,
			want: "proxy-providers[remote]: provider URL 无效",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := "" +
				"proxies:\n" +
				"  - name: keep\n" +
				"    type: ss\n" +
				"    server: 198.51.100.14\n" +
				"    port: 8388\n" +
				"    cipher: aes-128-gcm\n" +
				"    password: pw\n" +
				"proxy-providers:\n" +
				"  remote:\n" +
				"    type: http\n" +
				"    url: " + tc.url + "\n"
			res, err := ParseBytes([]byte(doc), ParseOptions{FetchProviders: true})
			if err != nil {
				t.Fatalf("ParseBytes: %v", err)
			}
			requireProviderWarning(t, res.Warnings, tc.want)
			for _, warning := range res.Warnings {
				if strings.Contains(warning, "SECRET-TOKEN") || strings.Contains(warning, "token=") {
					t.Fatalf("warning 泄漏了 token: %q", warning)
				}
			}
		})
	}
}

func TestHTTPProviderFollowsSharedRedirectCap(t *testing.T) {
	providerBody := "" +
		"proxies:\n" +
		"  - name: arrived\n" +
		"    type: ss\n" +
		"    server: 198.51.100.15\n" +
		"    port: 8388\n" +
		"    cipher: aes-128-gcm\n" +
		"    password: pw\n"

	newRedirectServer := func(t *testing.T, redirects int) (*httptest.Server, *atomic.Int32) {
		t.Helper()
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			n, _ := strconv.Atoi(r.URL.Query().Get("n"))
			if n < redirects {
				http.Redirect(w, r, fmt.Sprintf("/hop?n=%d", n+1), http.StatusFound)
				return
			}
			_, _ = io.WriteString(w, providerBody)
		}))
		t.Cleanup(srv.Close)
		return srv, &hits
	}

	t.Run("10 redirects allowed", func(t *testing.T) {
		srv, hits := newRedirectServer(t, 10)
		doc := "proxy-providers:\n  remote:\n    type: http\n    url: " + srv.URL + "/hop?n=0\n"
		res, err := ParseBytes([]byte(doc), ParseOptions{FetchProviders: true})
		if err != nil {
			t.Fatalf("ParseBytes: %v", err)
		}
		if len(res.Nodes) != 1 || res.Nodes[0].Name != "arrived" {
			t.Fatalf("10 跳内的 provider 应当正常下载: %#v", res.Nodes)
		}
		if got := hits.Load(); got != 11 {
			t.Fatalf("请求次数 = %d, want 11（初始请求 + 10 跳）", got)
		}
	})

	t.Run("11th redirect rejected before target", func(t *testing.T) {
		srv, hits := newRedirectServer(t, 11)
		doc := "proxy-providers:\n  remote:\n    type: http\n    url: " + srv.URL + "/hop?n=0&token=SECRET-TOKEN\n"
		res, err := ParseBytes([]byte(doc), ParseOptions{FetchProviders: true})
		if err == nil {
			t.Fatal("超过 10 跳重定向且没有其他节点时应当失败")
		}
		if got := hits.Load(); got != 11 {
			t.Fatalf("请求次数 = %d, want 11（不应请求第 11 跳目标）", got)
		}
		requireProviderWarning(t, res.Warnings, "proxy-providers[remote]: 下载 provider 失败: 重定向次数超过 10 次")
	})
}

func TestProviderDownloadOverLimitKeepsLegacyWording(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 1<<20+1))
	}))
	defer srv.Close()

	_, err := downloadProvider(srv.URL+"/sub?token="+testDownloadToken, nil, 1<<20)
	if err == nil {
		t.Fatal("超过上限的 provider 响应应当失败")
	}
	if want := "provider 超过 1 MiB 上限"; err.Error() != want {
		t.Fatalf("错误 = %q, want %q", err.Error(), want)
	}
	assertNoDownloadLeak(t, err, testDownloadToken, "token=", srv.URL)
}

func TestInlineProviderWithoutPayloadIsIgnored(t *testing.T) {
	doc := `
proxy-providers:
  empty:
    type: inline
proxies:
  - name: keep
    type: ss
    server: 198.51.100.10
    port: 8388
    cipher: aes-128-gcm
    password: pw
`
	res, err := ParseBytes([]byte(doc), ParseOptions{})
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if len(res.Nodes) != 1 || res.Nodes[0].Name != "keep" {
		t.Fatalf("unexpected nodes: %#v", res.Nodes)
	}
}

func requireProviderWarning(t *testing.T, warnings []string, want string) {
	t.Helper()
	for _, warning := range warnings {
		if warning == want {
			return
		}
	}
	t.Fatalf("warnings 缺少 %q，实际: %#v", want, warnings)
}
