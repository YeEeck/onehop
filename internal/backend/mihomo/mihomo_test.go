package mihomo

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"onehop/internal/backend"
	"onehop/internal/core"
	"onehop/internal/subscription"
)

// testBinary returns the mihomo used for integration tests, or skips.
//
// Setting MIHOMO_TEST_BIN (or ONEHOP_CORE) opts in, so a plain go test ./...
// stays hermetic and needs neither network nor an external binary. A core in
// the repo bin/ directory is picked up automatically for local runs.
func testBinary(t *testing.T) string {
	t.Helper()
	for _, candidate := range []string{os.Getenv("MIHOMO_TEST_BIN"), os.Getenv(CoreEnvVar)} {
		if candidate == "" {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
		t.Fatalf("指定的内核不存在: %s", candidate)
	}
	// Local development picks up whatever bin/ holds: a plain mihomo, the
	// platform-specific name the fetch scripts produce, or the Windows build.
	for _, name := range []string{
		coreFileName(),
		"mihomo-" + runtime.GOOS + "-" + runtime.GOARCH,
		"mihomo.exe",
	} {
		local, err := filepath.Abs(filepath.Join("..", "..", "..", "bin", name))
		if err == nil && usable(local) {
			return local
		}
	}
	t.Skip("未找到内核：设置 MIHOMO_TEST_BIN 或把 mihomo 放进 bin/ 后重跑")
	return ""
}

func sampleNodes(t *testing.T) []subscription.Node {
	t.Helper()
	res, err := subscription.LoadFile(filepath.Join("..", "..", "..", "testdata", "sample.yaml"), subscription.ParseOptions{})
	if err != nil {
		t.Fatalf("加载样例订阅失败: %v", err)
	}
	return res.Nodes
}

// TestGeneratedConfigPassesMihomoCheck is the strongest test in the suite:
// real mihomo must accept the config onehop generates.
func TestGeneratedConfigPassesMihomoCheck(t *testing.T) {
	binary := testBinary(t)
	nodes := sampleNodes(t)

	dir := t.TempDir()
	cfg, err := subscription.BuildConfig(nodes, subscription.RuntimeOptions{
		Port:           7890,
		Listen:         "127.0.0.1",
		ControllerPort: 19090,
		Secret:         "test-secret",
		Selected:       nodes[0].Name,
	})
	if err != nil {
		t.Fatalf("BuildConfig: %v", err)
	}
	configPath := filepath.Join(dir, RuntimeFileName)
	if err := os.WriteFile(configPath, cfg, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, binary, "-t", "-d", dir, "-f", configPath).CombinedOutput()
	if err != nil {
		t.Fatalf("mihomo -t 拒绝了生成的配置: %v 输出:\n%s", err, output)
	}
	if strings.Contains(strings.ToLower(string(output)), "level=error") {
		t.Fatalf("mihomo -t 报告了错误:\n%s", output)
	}
}

// TestGeneratedResolutionConfigPassesMihomoCheck proves the host/dns block
// carried for node entries under a hosts chain is accepted by the real core
// after the DNS listener has been remapped to loopback.
func TestGeneratedResolutionConfigPassesMihomoCheck(t *testing.T) {
	binary := testBinary(t)
	nodes := []subscription.Node{{
		Name:   "HK-01",
		Type:   "ss",
		Server: "old-entry.example.com",
		Port:   443,
		Raw: map[string]any{
			"name":     "HK-01",
			"type":     "ss",
			"server":   "old-entry.example.com",
			"port":     443,
			"cipher":   "aes-128-gcm",
			"password": "secret",
			"plugin":   "obfs",
			"plugin-opts": map[string]any{
				"mode": "http",
				"host": "fake.example.net",
			},
		},
	}}
	resolution := subscription.NameResolution{
		Hosts: map[string]any{"old-entry.example.com": "new-entry.example.net"},
		DNS: map[string]any{
			"enable":                  true,
			"listen":                  "0.0.0.0:7874",
			"use-hosts":               true,
			"enhanced-mode":           "fake-ip",
			"fake-ip-filter":          []any{"+.new-entry.example.net"},
			"nameserver":              []any{"https://223.5.5.5/dns-query"},
			"default-nameserver":      []any{"180.184.1.1"},
			"proxy-server-nameserver": []any{"udp://127.0.0.1:7874"},
		},
	}

	dir := t.TempDir()
	cfg, err := subscription.BuildConfig(nodes, subscription.RuntimeOptions{
		Port:           7890,
		Listen:         "127.0.0.1",
		ControllerPort: 19091,
		Secret:         "test-secret",
		Selected:       "HK-01",
		DNSPort:        17874,
		Resolution:     resolution,
	})
	if err != nil {
		t.Fatalf("BuildConfig: %v", err)
	}
	configPath := filepath.Join(dir, RuntimeFileName)
	if err := os.WriteFile(configPath, cfg, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, binary, "-t", "-d", dir, "-f", configPath).CombinedOutput()
	if err != nil {
		t.Fatalf("mihomo -t 拒绝了携带 hosts/dns 的配置: %v 输出:\n%s", err, output)
	}
	if strings.Contains(strings.ToLower(string(output)), "level=error") {
		t.Fatalf("mihomo -t 报告了错误:\n%s", output)
	}
}

// TestBackendStartSelectStop exercises the real lifecycle: spawn, ready-poll,
// hot switch through the control API, then shutdown.
func TestBackendStartSelectStop(t *testing.T) {
	binary := testBinary(t)
	nodes := sampleNodes(t)

	proxyPort, err := core.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	controllerPort, err := core.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	secret, err := core.RandomSecret()
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	engine, err := New(binary)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	running, err := engine.Start(ctx, backend.Spec{
		DataDir:        dir,
		Listen:         "127.0.0.1",
		Port:           proxyPort,
		Nodes:          nodes,
		Selected:       nodes[0].Name,
		ControllerPort: controllerPort,
		Secret:         secret,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = running.Stop(context.Background()) }()

	wantAddr := "127.0.0.1:" + strconv.Itoa(proxyPort)
	if got := running.ProxyAddr(); got != wantAddr {
		t.Fatalf("ProxyAddr = %q, want %q", got, wantAddr)
	}

	// Once Start returns, the proxy port must genuinely be taken.
	if err := core.CheckPort("127.0.0.1", proxyPort); err == nil {
		t.Fatal("启动后代理端口应当已被占用")
	}

	process, ok := running.(backend.Process)
	if !ok {
		t.Fatal("mihomo instance 应当实现 backend.Process")
	}
	pid := process.PID()
	if pid <= 0 {
		t.Fatalf("PID 无效: %d", pid)
	}

	// Switching nodes must not replace the process.
	if err := running.Select(nodes[1].Name); err != nil {
		t.Fatalf("Select: %v", err)
	}
	if process.PID() != pid {
		t.Fatal("切换节点后进程不应变化")
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer stopCancel()
	if err := running.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	// The port must be free again, proving the child really exited.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := core.CheckPort("127.0.0.1", proxyPort); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("停止后代理端口仍被占用")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestStartRejectsUnknownNode covers the pre-spawn validation path.
func TestStartRejectsUnknownNode(t *testing.T) {
	binary := testBinary(t)
	dir := t.TempDir()

	proxyPort, _ := core.FreePort()
	controllerPort, _ := core.FreePort()

	engine, err := New(binary)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	_, err = engine.Start(context.Background(), backend.Spec{
		DataDir:        dir,
		Listen:         "127.0.0.1",
		Port:           proxyPort,
		Nodes:          sampleNodes(t),
		Selected:       "不存在的节点",
		ControllerPort: controllerPort,
		Secret:         "s",
	})
	if err == nil {
		t.Fatal("未知节点应当导致启动失败")
	}
}

func TestFindCorePrefersExplicitPath(t *testing.T) {
	binary := testBinary(t)
	got, err := FindCore(binary, t.TempDir())
	if err != nil {
		t.Fatalf("FindCore: %v", err)
	}
	if filepath.Base(got) != filepath.Base(binary) {
		t.Fatalf("FindCore = %q, want %q", got, binary)
	}
}

func TestFindCoreReportsMissingEngine(t *testing.T) {
	t.Setenv(CoreEnvVar, "")
	t.Setenv("MIHOMO_BIN", "")
	t.Setenv("PATH", t.TempDir())
	if _, err := FindCore(filepath.Join(t.TempDir(), "nope"), t.TempDir()); err == nil {
		t.Fatal("找不到内核时应当报错")
	}
}

// TestMixedPortServesHTTPAndSOCKS5 proves the port really is mixed: both
// protocol handshakes must be answered on the same listener.
//
// The sample nodes are unroutable, so the proxy cannot reach anything — but a
// well-formed reply at the protocol level is exactly what "the mixed port
// works" means for this check.
func TestMixedPortServesHTTPAndSOCKS5(t *testing.T) {
	binary := testBinary(t)
	nodes := sampleNodes(t)

	proxyPort, err := core.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	controllerPort, err := core.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	secret, err := core.RandomSecret()
	if err != nil {
		t.Fatal(err)
	}

	engine, err := New(binary)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	running, err := engine.Start(ctx, backend.Spec{
		DataDir:        t.TempDir(),
		Listen:         "127.0.0.1",
		Port:           proxyPort,
		Nodes:          nodes,
		Selected:       nodes[0].Name,
		ControllerPort: controllerPort,
		Secret:         secret,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = running.Stop(context.Background()) }()

	addr := "127.0.0.1:" + strconv.Itoa(proxyPort)

	// SOCKS5: a greeting offering "no authentication" must be accepted.
	socks, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("连接代理端口失败: %v", err)
	}
	defer socks.Close()
	_ = socks.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := socks.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatalf("发送 SOCKS5 握手失败: %v", err)
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(socks, reply); err != nil {
		t.Fatalf("SOCKS5 未回应握手: %v", err)
	}
	if reply[0] != 0x05 || reply[1] != 0x00 {
		t.Fatalf("SOCKS5 握手回复异常: %v", reply)
	}

	// HTTP: an absolute-URI request must be answered as a forward proxy.
	httpConn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("连接代理端口失败: %v", err)
	}
	defer httpConn.Close()
	_ = httpConn.SetDeadline(time.Now().Add(10 * time.Second))
	request := "GET http://example.com/ HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\n\r\n"
	if _, err := httpConn.Write([]byte(request)); err != nil {
		t.Fatalf("发送 HTTP 请求失败: %v", err)
	}
	line, readErr := bufio.NewReader(httpConn).ReadString('\n')
	if readErr != nil && line == "" {
		t.Fatalf("HTTP 代理未响应: %v", readErr)
	}
	if !strings.HasPrefix(line, "HTTP/1.") {
		t.Fatalf("HTTP 响应格式异常: %q", line)
	}
}
