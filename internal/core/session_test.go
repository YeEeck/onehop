package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"onehop/internal/backend"
	"onehop/internal/subscription"
)

type fakeBackend struct {
	starts   int
	specs    []backend.Spec
	startErr error
	instance *fakeInstance
}

func (f *fakeBackend) Name() string { return "fake" }

func (f *fakeBackend) Start(_ context.Context, spec backend.Spec) (backend.Instance, error) {
	f.starts++
	f.specs = append(f.specs, spec)
	if f.startErr != nil {
		return nil, f.startErr
	}
	if f.instance == nil {
		f.instance = &fakeInstance{addr: "127.0.0.1:7890"}
	}
	return f.instance, nil
}

type fakeInstance struct {
	addr      string
	selected  string
	stops     int
	selectErr error
}

func (f *fakeInstance) ProxyAddr() string { return f.addr }
func (f *fakeInstance) PID() int          { return 4242 }
func (f *fakeInstance) LogPath() string   { return "/tmp/mihomo.log" }

func (f *fakeInstance) Select(node string) error {
	if f.selectErr != nil {
		return f.selectErr
	}
	f.selected = node
	return nil
}

func (f *fakeInstance) Stop(context.Context) error {
	f.stops++
	return nil
}

func testNodes() []subscription.Node {
	return []subscription.Node{
		{Name: "A", Type: "ss", Server: "203.0.113.1", Port: 8388},
		{Name: "B", Type: "ss", Server: "203.0.113.2", Port: 8388},
	}
}

func newTestSession(t *testing.T, b backend.Backend) (*Session, string) {
	t.Helper()
	dir := t.TempDir()
	runtimePath := filepath.Join(dir, "runtime.yaml")
	session, err := NewSession(Options{
		Backend: b,
		Spec: backend.Spec{
			DataDir:  dir,
			Listen:   "127.0.0.1",
			Port:     7890,
			Nodes:    testNodes(),
			Selected: "A",
		},
		RuntimeConfigPath: runtimePath,
	})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	return session, runtimePath
}

func TestNewSessionValidatesOptions(t *testing.T) {
	if _, err := NewSession(Options{}); err == nil {
		t.Error("空 backend 应当报错")
	}
	if _, err := NewSession(Options{Backend: &fakeBackend{}}); err == nil {
		t.Error("没有节点应当报错")
	}
	if _, err := NewSession(Options{
		Backend: &fakeBackend{},
		Spec:    backend.Spec{Nodes: testNodes()},
	}); err == nil {
		t.Error("没有运行配置路径应当报错")
	}
}

func TestStartBringsBackendUpOnChosenNode(t *testing.T) {
	engine := &fakeBackend{}
	session, _ := newTestSession(t, engine)

	if session.Running() {
		t.Fatal("新会话不应处于运行状态")
	}
	if err := session.Start(context.Background(), "B"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !session.Running() {
		t.Fatal("Start 之后应当处于运行状态")
	}
	if session.Selected() != "B" {
		t.Fatalf("Selected = %q, want B", session.Selected())
	}
	if engine.specs[0].Selected != "B" {
		t.Fatalf("传给 backend 的节点是 %q", engine.specs[0].Selected)
	}
}

func TestStartMintsControllerCredentialsWhenAbsent(t *testing.T) {
	engine := &fakeBackend{}
	session, _ := newTestSession(t, engine)

	if err := session.Start(context.Background(), "A"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	spec := engine.specs[0]
	if spec.ControllerPort < 1 || spec.ControllerPort > 65535 {
		t.Fatalf("controller 端口无效: %d", spec.ControllerPort)
	}
	if spec.DNSPort < 1 || spec.DNSPort > 65535 {
		t.Fatalf("DNS 端口无效: %d", spec.DNSPort)
	}
	if spec.DNSPort == spec.ControllerPort || spec.DNSPort == spec.Port {
		t.Fatalf("DNS 端口与代理/controller 端口冲突: dns=%d controller=%d proxy=%d", spec.DNSPort, spec.ControllerPort, spec.Port)
	}
	if len(spec.Secret) < 32 {
		t.Fatalf("controller secret 太短: %d", len(spec.Secret))
	}
}

func TestStartTwiceIsRejected(t *testing.T) {
	engine := &fakeBackend{}
	session, _ := newTestSession(t, engine)

	if err := session.Start(context.Background(), "A"); err != nil {
		t.Fatal(err)
	}
	if err := session.Start(context.Background(), "B"); err == nil {
		t.Fatal("重复启动应当报错")
	}
	if engine.starts != 1 {
		t.Fatalf("backend 只应被启动一次，实际 %d", engine.starts)
	}
}

func TestStartFailureLeavesSessionIdle(t *testing.T) {
	engine := &fakeBackend{startErr: errors.New("boom")}
	session, _ := newTestSession(t, engine)

	if err := session.Start(context.Background(), "A"); err == nil {
		t.Fatal("启动失败应当返回错误")
	}
	if session.Running() {
		t.Fatal("启动失败后不应处于运行状态")
	}
}

func TestSwitchUsesControllerNotRestart(t *testing.T) {
	engine := &fakeBackend{}
	session, _ := newTestSession(t, engine)

	if err := session.Start(context.Background(), "A"); err != nil {
		t.Fatal(err)
	}
	if err := session.Switch("B"); err != nil {
		t.Fatalf("Switch: %v", err)
	}
	if engine.instance.selected != "B" {
		t.Fatalf("内核应切换到 B，实际 %q", engine.instance.selected)
	}
	if engine.starts != 1 {
		t.Fatalf("切换不应重启内核，backend 启动次数 %d", engine.starts)
	}
	if session.Selected() != "B" {
		t.Fatalf("会话记录节点未更新: %q", session.Selected())
	}
}

func TestSwitchWithoutRunningCoreFails(t *testing.T) {
	session, _ := newTestSession(t, &fakeBackend{})
	if err := session.Switch("B"); err == nil {
		t.Fatal("未运行时切换应当报错")
	}
}

func TestSwitchPropagatesControllerError(t *testing.T) {
	engine := &fakeBackend{instance: &fakeInstance{addr: "127.0.0.1:7890", selectErr: errors.New("500")}}
	session, _ := newTestSession(t, engine)

	if err := session.Start(context.Background(), "A"); err != nil {
		t.Fatal(err)
	}
	if err := session.Switch("B"); err == nil {
		t.Fatal("controller 报错时应当返回错误")
	}
	if session.Selected() != "A" {
		t.Fatalf("切换失败后不应改动选中节点，实际 %q", session.Selected())
	}
}

func TestStopRemovesRuntimeConfig(t *testing.T) {
	engine := &fakeBackend{}
	session, runtimePath := newTestSession(t, engine)

	if err := os.WriteFile(runtimePath, []byte("secret: x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := session.Start(context.Background(), "A"); err != nil {
		t.Fatal(err)
	}
	if err := session.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if engine.instance.stops != 1 {
		t.Fatalf("内核应停止一次，实际 %d", engine.instance.stops)
	}
	if _, err := os.Stat(runtimePath); !os.IsNotExist(err) {
		t.Fatalf("含凭据的运行配置应当在停止后删除，实际 err=%v", err)
	}
	if session.Running() {
		t.Fatal("停止后不应处于运行状态")
	}
}

func TestStopIsIdempotent(t *testing.T) {
	engine := &fakeBackend{}
	session, _ := newTestSession(t, engine)

	if err := session.Stop(context.Background()); err != nil {
		t.Fatalf("空闲时 Stop 不应报错: %v", err)
	}
	if err := session.Start(context.Background(), "A"); err != nil {
		t.Fatal(err)
	}
	if err := session.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := session.Stop(context.Background()); err != nil {
		t.Fatalf("重复 Stop 不应报错: %v", err)
	}
}

func TestRestartStopsThenStarts(t *testing.T) {
	engine := &fakeBackend{}
	session, _ := newTestSession(t, engine)

	if err := session.Start(context.Background(), "A"); err != nil {
		t.Fatal(err)
	}
	if err := session.Restart(context.Background(), "B"); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if engine.starts != 2 {
		t.Fatalf("重启应当重新启动一次，实际启动 %d 次", engine.starts)
	}
	if engine.instance.stops != 1 {
		t.Fatalf("重启应当先停止，实际停止 %d 次", engine.instance.stops)
	}
	if session.Selected() != "B" {
		t.Fatalf("重启后应停在 B，实际 %q", session.Selected())
	}
}

func TestStateReportsProcessDetails(t *testing.T) {
	engine := &fakeBackend{instance: &fakeInstance{addr: "127.0.0.1:7890"}}
	session, _ := newTestSession(t, engine)

	state := session.State()
	if state.Running {
		t.Fatal("启动前不应报告运行中")
	}

	if err := session.Start(context.Background(), "A"); err != nil {
		t.Fatal(err)
	}
	state = session.State()
	if !state.Running || state.Node != "A" || state.ProxyAddr != "127.0.0.1:7890" {
		t.Fatalf("状态异常: %#v", state)
	}
	if state.PID != 4242 || state.LogPath != "/tmp/mihomo.log" {
		t.Fatalf("进程信息未透出: %#v", state)
	}
}
