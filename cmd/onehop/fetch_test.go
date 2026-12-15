package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	fetchTestToken = "SECRET-TOKEN"
	fetchTestName  = "subscription.yaml"
	fetchContract  = "已保存: ./subscription.yaml\n下一步: onehop check -c ./subscription.yaml\n"
)

type cliRun struct {
	err    error
	stdout string
	stderr string
}

// runCLI drives dispatch with dir as the process working directory and
// captures process-level stdout and stderr. Tests that call it must not call
// t.Parallel: it temporarily swaps the working directory and standard streams.
func runCLI(t *testing.T, dir string, args ...string) cliRun {
	t.Helper()

	captureDir := t.TempDir()
	outFile, err := os.CreateTemp(captureDir, "stdout-*")
	if err != nil {
		t.Fatalf("创建 stdout 捕获文件: %v", err)
	}
	errFile, err := os.CreateTemp(captureDir, "stderr-*")
	if err != nil {
		_ = outFile.Close()
		t.Fatalf("创建 stderr 捕获文件: %v", err)
	}

	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("获取当前工作目录: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("切换到临时工作目录: %v", err)
	}
	defer func() {
		if err := os.Chdir(oldWD); err != nil {
			t.Errorf("恢复工作目录失败: %v", err)
		}
	}()

	oldStdout, oldStderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outFile, errFile
	runErr := func() error {
		defer func() {
			os.Stdout, os.Stderr = oldStdout, oldStderr
		}()
		return dispatch(args)
	}()

	if err := outFile.Close(); err != nil {
		t.Fatalf("关闭 stdout 捕获文件: %v", err)
	}
	if err := errFile.Close(); err != nil {
		t.Fatalf("关闭 stderr 捕获文件: %v", err)
	}
	stdout, err := os.ReadFile(outFile.Name())
	if err != nil {
		t.Fatalf("读取 stdout 捕获文件: %v", err)
	}
	stderr, err := os.ReadFile(errFile.Name())
	if err != nil {
		t.Fatalf("读取 stderr 捕获文件: %v", err)
	}
	return cliRun{err: runErr, stdout: string(stdout), stderr: string(stderr)}
}

func cliExitStatus(err error) int {
	if err == nil {
		return 0
	}
	var code exitCode
	if errors.As(err, &code) {
		return int(code)
	}
	return 1
}

func requireUsageExit(t *testing.T, r cliRun) {
	t.Helper()
	var code exitCode
	if !errors.As(r.err, &code) || int(code) != 2 {
		t.Fatalf("应当是用法错误（exitCode 2），实际 err=%v（退出状态 %d）, stdout=%q, stderr=%q",
			r.err, cliExitStatus(r.err), r.stdout, r.stderr)
	}
	if r.stdout != "" {
		t.Fatalf("用法错误不应写 stdout: %q", r.stdout)
	}
	if !strings.Contains(r.stderr, "错误:") {
		t.Fatalf("用法错误应在 stderr 说明原因: %q", r.stderr)
	}
}

func requireRuntimeExit(t *testing.T, r cliRun) {
	t.Helper()
	if r.err == nil {
		t.Fatalf("应当失败，实际成功; stdout=%q stderr=%q", r.stdout, r.stderr)
	}
	var code exitCode
	if errors.As(r.err, &code) {
		t.Fatalf("运行期失败不应返回 exitCode（实际 %d）: %v", int(code), r.err)
	}
	if r.stdout != "" {
		t.Fatalf("运行期失败不应写 stdout: %q", r.stdout)
	}
}

func requireNoLeak(t *testing.T, where, text string, leaks ...string) {
	t.Helper()
	for _, leak := range leaks {
		if leak != "" && strings.Contains(text, leak) {
			t.Fatalf("%s 泄漏了 %q: %q", where, leak, text)
		}
	}
}

func requireNoTargetOrFiles(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(dir, fetchTestName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("失败后目标不应存在，Lstat err=%v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取工作目录: %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		t.Fatalf("失败后工作目录应当为空，实际: %v", names)
	}
}

func requireOnlyTarget(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取工作目录: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != fetchTestName {
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		t.Fatalf("工作目录应当只有 %s，实际: %v", fetchTestName, names)
	}
}

func newFetchBodyServer(t *testing.T, status int, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestFetchSuccessSavesRawBytesAndPrintsExactContract(t *testing.T) {
	dir := t.TempDir()
	// No final newline, comments, an unknown field and CRLF-free whitespace all
	// must survive byte-for-byte.
	body := "# keep me\nmixed-port: 7890\nproxies:\n  - name: node-a\n    type: ss\n    server: 198.51.100.1\n    port: 8388\n    cipher: aes-128-gcm\n    password: pw\nunknown-field:\n  nested: true\n\n# trailing comment without final newline"

	var hits atomic.Int32
	var method, userAgent atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		method.Store(r.Method)
		userAgent.Store(r.Header.Get("User-Agent"))
		// Content-Type is not part of validation: the YAML bytes are.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	rawURL := srv.URL + "/sub?token=" + fetchTestToken
	r := runCLI(t, dir, "fetch", rawURL)
	if r.err != nil {
		t.Fatalf("fetch 应当成功: %v; stdout=%q stderr=%q", r.err, r.stdout, r.stderr)
	}
	if got := cliExitStatus(r.err); got != 0 {
		t.Fatalf("退出状态 = %d, want 0", got)
	}
	if r.stdout != fetchContract {
		t.Fatalf("stdout = %q, want %q", r.stdout, fetchContract)
	}
	if r.stderr != "" {
		t.Fatalf("成功时 stderr 应当为空: %q", r.stderr)
	}
	if hits.Load() != 1 {
		t.Fatalf("请求次数 = %d, want 1", hits.Load())
	}
	if got := method.Load(); got != http.MethodGet {
		t.Fatalf("请求方法 = %v, want GET", got)
	}
	if got := userAgent.Load(); got != "clash.meta" {
		t.Fatalf("User-Agent = %v, want clash.meta", got)
	}

	target := filepath.Join(dir, fetchTestName)
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("目标文件应当存在: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("读取目标文件: %v", err)
	}
	if !bytes.Equal(got, []byte(body)) {
		t.Fatalf("保存内容与响应字节不一致:\n got %q\nwant %q", got, []byte(body))
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("目标文件权限 = %o, want 600", info.Mode().Perm())
	}
	requireOnlyTarget(t, dir)
	requireNoLeak(t, "stdout", r.stdout, rawURL, fetchTestToken, "token=", "node-a", "password: pw")
	requireNoLeak(t, "stderr", r.stderr, rawURL, fetchTestToken, "token=", "node-a", "password: pw")
}

func TestFetchAcceptsProxyProvidersOnlyWithoutDownloadingThem(t *testing.T) {
	dir := t.TempDir()

	var providerHits atomic.Int32
	providerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		providerHits.Add(1)
		_, _ = io.WriteString(w, "proxies:\n  - name: should-not-be-fetched\n")
	}))
	defer providerSrv.Close()

	providerURL := providerSrv.URL + "/provider?token=PROVIDER-SECRET"
	body := "proxy-providers:\n  remote:\n    type: http\n    url: \"" + providerURL + "\"\n    path: ./remote.yaml\n"

	subSrv, subHits := newFetchBodyServer(t, http.StatusOK, body)
	r := runCLI(t, dir, "fetch", subSrv.URL+"/sub?token="+fetchTestToken)
	if r.err != nil {
		t.Fatalf("只有 proxy-providers 的订阅应当通过结构校验: %v", r.err)
	}
	if r.stdout != fetchContract {
		t.Fatalf("stdout = %q, want %q", r.stdout, fetchContract)
	}
	if r.stderr != "" {
		t.Fatalf("成功时 stderr 应当为空: %q", r.stderr)
	}
	if subHits.Load() != 1 {
		t.Fatalf("订阅链接请求次数 = %d, want 1", subHits.Load())
	}
	if providerHits.Load() != 0 {
		t.Fatalf("fetch 不应当下载 proxy-providers，实际请求 %d 次", providerHits.Load())
	}
	got, err := os.ReadFile(filepath.Join(dir, fetchTestName))
	if err != nil {
		t.Fatalf("读取目标文件: %v", err)
	}
	if !bytes.Equal(got, []byte(body)) {
		t.Fatalf("保存内容与响应字节不一致:\n got %q\nwant %q", got, []byte(body))
	}
	requireOnlyTarget(t, dir)
	leaks := []string{providerURL, providerSrv.URL, "PROVIDER-SECRET", "should-not-be-fetched", subSrv.URL, fetchTestToken, "token="}
	requireNoLeak(t, "stdout", r.stdout, leaks...)
	requireNoLeak(t, "stderr", r.stderr, leaks...)
}

func TestFetchAcceptsIncompleteProxyEntries(t *testing.T) {
	dir := t.TempDir()
	body := "proxies:\n  - name: only-a-name\n"
	srv, _ := newFetchBodyServer(t, http.StatusOK, body)

	r := runCLI(t, dir, "fetch", srv.URL+"/sub")
	if r.err != nil {
		t.Fatalf("轻量结构校验不应检查节点字段: %v", r.err)
	}
	if r.stdout != fetchContract {
		t.Fatalf("stdout = %q, want %q", r.stdout, fetchContract)
	}
	got, err := os.ReadFile(filepath.Join(dir, fetchTestName))
	if err != nil {
		t.Fatalf("读取目标文件: %v", err)
	}
	if !bytes.Equal(got, []byte(body)) {
		t.Fatalf("保存内容与响应字节不一致:\n got %q\nwant %q", got, []byte(body))
	}
}

func TestFetchRejectsUnsupportedResponseContent(t *testing.T) {
	const marker = "SECRET-BODY-MARKER"
	base64Sub := base64.StdEncoding.EncodeToString([]byte("ss://YWVzLTI1Ni1nY206cGFzc0BleGFtcGxlLmNvbTo4Mzg4#node\nvmess://eyJhZGQiOiJleGFtcGxlLmNvbSJ9\n"))

	cases := []struct {
		name  string
		body  string
		leaks []string
	}{
		{name: "empty response", body: ""},
		{name: "plain text", body: "not a subscription " + marker + "\n", leaks: []string{marker}},
		{name: "malformed yaml", body: "proxies: [unclosed " + marker + "\n", leaks: []string{marker}},
		{
			name:  "html login page",
			body:  "<!DOCTYPE html>\n<html><body><form>" + marker + "</form></body></html>\n",
			leaks: []string{marker, "<html", "<form"},
		},
		{name: "base64 general subscription", body: base64Sub + "\n", leaks: []string{base64Sub, base64Sub[:24]}},
		{
			name:  "only rules yaml",
			body:  "rules:\n  - DOMAIN-SUFFIX,example.com,DIRECT\n" + marker + ": " + marker + "\n",
			leaks: []string{marker, "DOMAIN-SUFFIX"},
		},
		{name: "proxies empty list", body: "proxies: []\nmarker: " + marker + "\n", leaks: []string{marker}},
		{name: "proxies null", body: "proxies:\nmarker: " + marker + "\n", leaks: []string{marker}},
		{name: "proxies wrong type mapping", body: "proxies:\n  name: " + marker + "\n", leaks: []string{marker}},
		{name: "proxies wrong type scalar", body: "proxies: " + marker + "\n", leaks: []string{marker}},
		{name: "proxy-providers empty mapping", body: "proxy-providers: {}\nmarker: " + marker + "\n", leaks: []string{marker}},
		{name: "proxy-providers wrong type list", body: "proxy-providers:\n  - " + marker + "\n", leaks: []string{marker}},
		{name: "top-level sequence", body: "- " + marker + "\n", leaks: []string{marker}},
		{name: "top-level scalar", body: marker + "\n", leaks: []string{marker}},
		{name: "mapping without proxies or providers", body: "mixed-port: 7890\nmarker: " + marker + "\n", leaks: []string{marker}},
		{name: "empty yaml document", body: "---\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			srv, hits := newFetchBodyServer(t, http.StatusOK, tc.body)
			rawURL := srv.URL + "/sub?token=" + fetchTestToken
			r := runCLI(t, dir, "fetch", rawURL)

			requireRuntimeExit(t, r)
			if hits.Load() != 1 {
				t.Fatalf("请求次数 = %d, want 1", hits.Load())
			}
			msg := r.err.Error()
			for _, want := range []string{"只接受", "mihomo/Clash YAML 订阅", "base64", "HTML"} {
				if !strings.Contains(msg, want) {
					t.Fatalf("校验错误缺少 %q: %v", want, r.err)
				}
			}
			leaks := append([]string{rawURL, srv.URL, fetchTestToken, "token="}, tc.leaks...)
			requireNoLeak(t, "err", msg, leaks...)
			requireNoLeak(t, "stderr", r.stderr, leaks...)
			requireNoLeak(t, "stdout", r.stdout, leaks...)
			requireNoTargetOrFiles(t, dir)
		})
	}
}

func TestFetchUsageErrors(t *testing.T) {
	srv, hits := newFetchBodyServer(t, http.StatusOK, "proxies:\n  - name: valid\n")

	cases := []struct {
		name string
		args []string
	}{
		{name: "missing url", args: []string{"fetch"}},
		{name: "extra positional argument", args: []string{"fetch", srv.URL + "/sub?token=" + fetchTestToken, "extra"}},
		{name: "url without scheme", args: []string{"fetch", "example.invalid/subscription?token=" + fetchTestToken}},
		{name: "unsupported scheme", args: []string{"fetch", "ftp://example.invalid/subscription?token=" + fetchTestToken}},
		{name: "malformed url", args: []string{"fetch", "://bad?token=" + fetchTestToken}},
		{name: "url without host", args: []string{"fetch", "http:///subscription?token=" + fetchTestToken}},
		{name: "url with empty hostname", args: []string{"fetch", "http://:8080/subscription?token=" + fetchTestToken}},
		{name: "empty url", args: []string{"fetch", ""}},
		{name: "unknown flag", args: []string{"fetch", "--bogus", srv.URL + "/sub?token=" + fetchTestToken}},
		{name: "unknown flag carrying url", args: []string{"fetch", "--url=" + srv.URL + "/sub?token=" + fetchTestToken}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			r := runCLI(t, dir, tc.args...)
			requireUsageExit(t, r)
			leaks := []string{srv.URL, fetchTestToken, "token=", "example.invalid"}
			requireNoLeak(t, "stderr", r.stderr, leaks...)
			requireNoLeak(t, "stdout", r.stdout, leaks...)
			requireNoTargetOrFiles(t, dir)
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("用法错误时不应发出请求，实际 %d 次", hits.Load())
	}
}

func TestFetchRefusesExistingTargetBeforeAnyRequest(t *testing.T) {
	t.Run("regular file", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, fetchTestName)
		original := []byte("keep this subscription\n")
		if err := os.WriteFile(target, original, 0o644); err != nil {
			t.Fatal(err)
		}
		srv, hits := newFetchBodyServer(t, http.StatusOK, "proxies:\n  - name: replacement\n")
		r := runCLI(t, dir, "fetch", srv.URL+"/sub?token="+fetchTestToken)

		requireRuntimeExit(t, r)
		if hits.Load() != 0 {
			t.Fatalf("目标已存在时不应发出请求，实际 %d 次", hits.Load())
		}
		if !strings.Contains(r.err.Error(), "已存在") {
			t.Fatalf("错误应当说明目标已存在: %v", r.err)
		}
		requireNoLeak(t, "err", r.err.Error(), srv.URL, fetchTestToken, "token=")
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("读取已有目标: %v", err)
		}
		if !bytes.Equal(got, original) {
			t.Fatalf("已有目标被修改: %q", got)
		}
		requireOnlyTarget(t, dir)
	})

	t.Run("directory", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, fetchTestName)
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatal(err)
		}
		srv, hits := newFetchBodyServer(t, http.StatusOK, "proxies:\n  - name: replacement\n")
		r := runCLI(t, dir, "fetch", srv.URL+"/sub?token="+fetchTestToken)

		requireRuntimeExit(t, r)
		if hits.Load() != 0 {
			t.Fatalf("目标已存在时不应发出请求，实际 %d 次", hits.Load())
		}
		if !strings.Contains(r.err.Error(), "目录") {
			t.Fatalf("错误应当说明目标是目录: %v", r.err)
		}
		info, err := os.Stat(target)
		if err != nil {
			t.Fatalf("目标目录应当保留: %v", err)
		}
		if !info.IsDir() {
			t.Fatalf("目标应当仍是目录")
		}
		requireOnlyTarget(t, dir)
	})
}

func TestFetchDownloadFailuresAreRuntimeErrors(t *testing.T) {
	t.Run("non-2xx does not leak body or url", func(t *testing.T) {
		dir := t.TempDir()
		const body = "SECRET-BODY-MARKER"
		srv, hits := newFetchBodyServer(t, http.StatusUnauthorized, body)
		rawURL := srv.URL + "/sub?token=" + fetchTestToken
		r := runCLI(t, dir, "fetch", rawURL)

		requireRuntimeExit(t, r)
		if hits.Load() != 1 {
			t.Fatalf("请求次数 = %d, want 1", hits.Load())
		}
		if !strings.Contains(r.err.Error(), "401") {
			t.Fatalf("错误应当包含状态码: %v", r.err)
		}
		leaks := []string{rawURL, srv.URL, fetchTestToken, "token=", body}
		requireNoLeak(t, "err", r.err.Error(), leaks...)
		requireNoLeak(t, "stderr", r.stderr, leaks...)
		requireNoLeak(t, "stdout", r.stdout, leaks...)
		requireNoTargetOrFiles(t, dir)
	})

	t.Run("transport failure", func(t *testing.T) {
		dir := t.TempDir()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "proxies:\n  - name: never-reached\n")
		}))
		rawURL := srv.URL + "/sub?token=" + fetchTestToken
		srv.Close()

		r := runCLI(t, dir, "fetch", rawURL)
		requireRuntimeExit(t, r)
		leaks := []string{rawURL, srv.URL, fetchTestToken, "token="}
		requireNoLeak(t, "err", r.err.Error(), leaks...)
		requireNoLeak(t, "stderr", r.stderr, leaks...)
		requireNoLeak(t, "stdout", r.stdout, leaks...)
		requireNoTargetOrFiles(t, dir)
	})
}

func TestRunListCheckStayLocalOnly(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "proxies:\n  - name: from-url\n")
	}))
	defer srv.Close()

	rawURL := srv.URL + "/sub?token=" + fetchTestToken
	for _, command := range []string{"run", "list", "check"} {
		t.Run(command, func(t *testing.T) {
			dir := t.TempDir()
			r := runCLI(t, dir, command, "-c", rawURL, "--no-provider")
			requireRuntimeExit(t, r)
			requireNoTargetOrFiles(t, dir)
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("-c 指向订阅链接时不应发起下载，实际请求 %d 次", hits.Load())
	}
}

func TestUsageIncludesFetch(t *testing.T) {
	r := runCLI(t, t.TempDir(), "help")
	if r.err != nil {
		t.Fatalf("help 应当成功: %v", r.err)
	}
	if r.stderr != "" {
		t.Fatalf("help 不应写 stderr: %q", r.stderr)
	}
	for _, want := range []string{"onehop fetch", "<订阅链接>", "./subscription.yaml"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("help 缺少 %q:\n%s", want, r.stdout)
		}
	}
}
