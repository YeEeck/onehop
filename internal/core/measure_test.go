package core

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"onehop/internal/backend"
	"onehop/internal/probe"
	"onehop/internal/subscription"
)

// instanceBackend hands out one prepared instance, so a test can choose whether
// the core it gets supports the optional relay capability.
type instanceBackend struct{ instance backend.Instance }

func (b *instanceBackend) Name() string { return "fake" }

func (b *instanceBackend) Start(context.Context, backend.Spec) (backend.Instance, error) {
	return b.instance, nil
}

// relayCore is a running core that implements the optional relay capability. It
// records every call, which is how a test proves the session skipped it.
type relayCore struct {
	fakeInstance
	latency time.Duration
	err     error

	calls []relayCall
}

// relayCall is what the session asked the core for.
type relayCall struct {
	node    string
	target  string
	timeout time.Duration
}

func (c *relayCore) MeasureRelay(_ context.Context, node, target string, timeout time.Duration) (time.Duration, error) {
	c.calls = append(c.calls, relayCall{node: node, target: target, timeout: timeout})
	if c.err != nil {
		return 0, c.err
	}
	return c.latency, nil
}

// newIdleSession builds a session on b and nodes without starting anything. An
// empty target and a zero timeout leave the relay defaults to NewSession.
func newIdleSession(t *testing.T, b backend.Backend, nodes []subscription.Node, target string, timeout time.Duration) *Session {
	t.Helper()
	dir := t.TempDir()
	session, err := NewSession(Options{
		Backend: b,
		Spec: backend.Spec{
			DataDir:  dir,
			Listen:   "127.0.0.1",
			Port:     7890,
			Nodes:    nodes,
			Selected: nodes[0].Name,
		},
		RuntimeConfigPath: filepath.Join(dir, "runtime.yaml"),
		RelayTarget:       target,
		RelayTimeout:      timeout,
	})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	return session
}

// newMeasureSession builds a session on the given nodes with no core running.
func newMeasureSession(t *testing.T, nodes []subscription.Node) *Session {
	t.Helper()
	return newIdleSession(t, &fakeBackend{}, nodes, "", 0)
}

// newRelaySession builds a session around one prepared core that is NOT started:
// the caller decides whether to bring it up.
func newRelaySession(t *testing.T, nodes []subscription.Node, core backend.Instance, target string, timeout time.Duration) *Session {
	t.Helper()
	return newIdleSession(t, &instanceBackend{instance: core}, nodes, target, timeout)
}

// listenLocal opens a loopback listener and returns it with the host and port a
// measurement should dial. Closing it makes the same address refuse.
func listenLocal(t *testing.T) (net.Listener, string, int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("无法在本机监听: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()

	host, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatalf("无法解析监听地址: %v", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("端口不是数字 %q: %v", portText, err)
	}
	return listener, host, port
}

func TestMeasureHandshakeSucceedsWithoutRunningCore(t *testing.T) {
	_, host, port := listenLocal(t)
	session := newMeasureSession(t, []subscription.Node{
		{Name: "LOCAL", Type: "ss", Server: host, Port: port},
	})
	// The session holds no backend instance at all; measuring must neither need
	// one nor panic without one.
	if session.Running() {
		t.Fatal("测握手不需要内核，会话应当处于空闲状态")
	}

	result, err := session.Measure(context.Background(), "LOCAL")
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if result.Node != "LOCAL" {
		t.Fatalf("结果应当属于 LOCAL，实际 %q", result.Node)
	}
	if result.Handshake.Verdict != VerdictMeasured {
		t.Fatalf("本机监听器应当测得数字，实际 %v（%v）", result.Handshake.Verdict, result.Handshake.Err)
	}
	// A loopback handshake can legitimately measure zero when the clock ticks
	// coarser than the dial, so this is a range, not a positive number.
	if result.Handshake.Latency < 0 || result.Handshake.Latency > probe.HandshakeTimeout {
		t.Fatalf("握手耗时应当落在超时预算内，实际 %v", result.Handshake.Latency)
	}
}

func TestMeasureHandshakeReportsDialFailure(t *testing.T) {
	listener, host, port := listenLocal(t)
	listener.Close()

	session := newMeasureSession(t, []subscription.Node{
		{Name: "CLOSED", Type: "trojan", Server: host, Port: port},
	})
	result, err := session.Measure(context.Background(), "CLOSED")
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if result.Handshake.Verdict != VerdictFailed {
		t.Fatalf("已关闭的端口应当失败，实际 %v", result.Handshake.Verdict)
	}
	if result.Handshake.Err != probe.ErrDialFailed {
		t.Fatalf("失败类别应当是连接失败，实际 %v", result.Handshake.Err)
	}
}

func TestMeasureHandshakeSkipsUDPTransportNodes(t *testing.T) {
	// The address is a closed local port: dialing it would report 连接失败, so a
	// not-applicable answer proves the measurement never dialed.
	listener, host, port := listenLocal(t)
	listener.Close()

	session := newMeasureSession(t, []subscription.Node{
		{Name: "HY2", Type: "hysteria2", Server: host, Port: port},
		{Name: "SS", Type: "ss", Server: host, Port: port},
	})

	result, err := session.Measure(context.Background(), "HY2")
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if result.Handshake.Verdict != VerdictNotApplicable {
		t.Fatalf("UDP 传输节点应当是 不适用，实际 %v", result.Handshake.Verdict)
	}
	if result.Handshake.Latency != 0 || result.Handshake.Err != nil {
		t.Fatalf("不适用时不应留下耗时或错误: %#v", result.Handshake)
	}

	// The same address on a TCP node is really dialed, so the answer above came
	// from the node type and not from the address.
	tcp, err := session.Measure(context.Background(), "SS")
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if tcp.Handshake.Verdict != VerdictFailed {
		t.Fatalf("TCP 节点应当真的拨号并失败，实际 %v", tcp.Handshake.Verdict)
	}
}

func TestMeasureRelayAsksTheRunningCore(t *testing.T) {
	_, host, port := listenLocal(t)
	core := &relayCore{latency: 245 * time.Millisecond}
	session := newRelaySession(t, []subscription.Node{
		{Name: "LOCAL", Type: "ss", Server: host, Port: port},
	}, core, "", 0)
	if err := session.Start(context.Background(), "LOCAL"); err != nil {
		t.Fatalf("Start: %v", err)
	}

	result, err := session.Measure(context.Background(), "LOCAL")
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if result.Relay.Verdict != VerdictMeasured {
		t.Fatalf("内核给了数字时应当是 Measured，实际 %v（%v）", result.Relay.Verdict, result.Relay.Err)
	}
	if result.Relay.Latency != 245*time.Millisecond {
		t.Fatalf("经节点延迟 = %v, want 245ms", result.Relay.Latency)
	}
	if result.Handshake.Verdict != VerdictMeasured {
		t.Fatalf("同一次测量也应当给出握手值，实际 %v", result.Handshake.Verdict)
	}
	if len(core.calls) != 1 {
		t.Fatalf("应当只问内核一次，实际 %d", len(core.calls))
	}

	call := core.calls[0]
	if call.node != "LOCAL" {
		t.Errorf("节点名 = %q, want LOCAL", call.node)
	}
	// Defaults live in the session, so empty Options still measures the documented
	// target with the documented budget.
	if call.target != DefaultRelayTarget {
		t.Errorf("测试目标 = %q, want %q", call.target, DefaultRelayTarget)
	}
	if call.timeout != DefaultRelayTimeout {
		t.Errorf("单次超时 = %v, want %v", call.timeout, DefaultRelayTimeout)
	}
	if !session.Running() {
		t.Error("测量不应改变内核状态")
	}
	if session.Selected() != "LOCAL" {
		t.Errorf("测量不应切换节点，实际 %q", session.Selected())
	}
}

func TestMeasureRelayUsesTheConfiguredTargetAndTimeout(t *testing.T) {
	// A closed local port keeps the handshake fast; only the relay is under test.
	listener, host, port := listenLocal(t)
	listener.Close()

	core := &relayCore{latency: 10 * time.Millisecond}
	session := newRelaySession(t, []subscription.Node{
		{Name: "A", Type: "ss", Server: host, Port: port},
	}, core, "https://example.com/generate_204", 1500*time.Millisecond)
	if err := session.Start(context.Background(), "A"); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if _, err := session.Measure(context.Background(), "A"); err != nil {
		t.Fatalf("Measure: %v", err)
	}
	call := core.calls[0]
	if call.target != "https://example.com/generate_204" {
		t.Errorf("测试目标 = %q, want 配置的那个", call.target)
	}
	if call.timeout != 1500*time.Millisecond {
		t.Errorf("单次超时 = %v, want 1.5s", call.timeout)
	}
}

func TestMeasureRelayStillRunsForUDPTransportNodes(t *testing.T) {
	listener, host, port := listenLocal(t)
	listener.Close()

	// A UDP 传输节点 has no TCP handshake, but the core can still send a request
	// through it: the two metrics are independent.
	core := &relayCore{latency: 88 * time.Millisecond}
	session := newRelaySession(t, []subscription.Node{
		{Name: "HY2", Type: "hysteria2", Server: host, Port: port},
	}, core, "", 0)
	if err := session.Start(context.Background(), "HY2"); err != nil {
		t.Fatalf("Start: %v", err)
	}

	result, err := session.Measure(context.Background(), "HY2")
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if result.Handshake.Verdict != VerdictNotApplicable {
		t.Fatalf("UDP 传输节点的握手应当是 不适用，实际 %v", result.Handshake.Verdict)
	}
	if result.Relay.Verdict != VerdictMeasured || result.Relay.Latency != 88*time.Millisecond {
		t.Fatalf("UDP 传输节点照常测经节点，实际 %#v", result.Relay)
	}
	if len(core.calls) != 1 {
		t.Fatalf("应当问内核一次，实际 %d", len(core.calls))
	}
}

func TestMeasureRelayIsUnsupportedWithoutTheCapability(t *testing.T) {
	_, host, port := listenLocal(t)
	// A core that does not implement backend.Relay: starting it cannot change
	// that, so the answer is 不支持 and never an error.
	session := newRelaySession(t, []subscription.Node{
		{Name: "LOCAL", Type: "ss", Server: host, Port: port},
	}, &fakeInstance{addr: "127.0.0.1:7890"}, "", 0)
	if err := session.Start(context.Background(), "LOCAL"); err != nil {
		t.Fatalf("Start: %v", err)
	}

	result, err := session.Measure(context.Background(), "LOCAL")
	if err != nil {
		t.Fatalf("后端不支持时不应报错: %v", err)
	}
	if result.Relay.Verdict != VerdictUnsupported {
		t.Fatalf("后端不提供可选能力时应当是 不支持，实际 %v", result.Relay.Verdict)
	}
	if result.Relay.Err != nil || result.Relay.Latency != 0 {
		t.Fatalf("不支持时不应留下耗时或错误: %#v", result.Relay)
	}
	if result.Handshake.Verdict != VerdictMeasured {
		t.Fatalf("握手与后端无关，应当照常测得数字，实际 %v", result.Handshake.Verdict)
	}
}

func TestMeasureSkipsRelayWhenTheCoreIsStopped(t *testing.T) {
	_, host, port := listenLocal(t)
	core := &relayCore{latency: 245 * time.Millisecond}
	session := newRelaySession(t, []subscription.Node{
		{Name: "LOCAL", Type: "ss", Server: host, Port: port},
	}, core, "", 0)

	if session.Running() {
		t.Fatal("会话应当处于空闲状态")
	}

	result, err := session.Measure(context.Background(), "LOCAL")
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if result.Relay.Verdict != VerdictNeedsCore {
		t.Fatalf("内核没在跑时应当是 NeedsCore，实际 %v", result.Relay.Verdict)
	}
	if result.Relay.Err != nil {
		t.Fatalf("内核没在跑不是错误: %v", result.Relay.Err)
	}
	if len(core.calls) != 0 {
		t.Fatalf("内核没在跑时不应调用后端，实际调用 %d 次", len(core.calls))
	}
	if result.Handshake.Verdict != VerdictMeasured || result.Handshake.Latency < 0 {
		t.Fatalf("握手不依赖内核，应当照常测得数字，实际 %#v", result.Handshake)
	}
	if session.Running() {
		t.Fatal("测量不应启动内核")
	}
}

func TestMeasureRelayReportsWhatTheCoreSaid(t *testing.T) {
	_, host, port := listenLocal(t)
	core := &relayCore{err: errors.New("超时")}
	session := newRelaySession(t, []subscription.Node{
		{Name: "LOCAL", Type: "ss", Server: host, Port: port},
	}, core, "", 0)
	if err := session.Start(context.Background(), "LOCAL"); err != nil {
		t.Fatalf("Start: %v", err)
	}

	result, err := session.Measure(context.Background(), "LOCAL")
	if err != nil {
		t.Fatalf("内核报错不是 Measure 的错误: %v", err)
	}
	if result.Relay.Verdict != VerdictFailed {
		t.Fatalf("内核报错时应当是 Failed，实际 %v", result.Relay.Verdict)
	}
	if result.Relay.Err == nil || !strings.Contains(result.Relay.Err.Error(), "超时") {
		t.Fatalf("失败原因应当保留内核的说法，实际 %v", result.Relay.Err)
	}
	if result.Relay.Latency != 0 {
		t.Errorf("失败时不应留下耗时，实际 %v", result.Relay.Latency)
	}
}

// TestHasReadingIsOnlyTrueForAMeasuredNumber pins the predicate the list uses to
// decide whether a result may rank a node: every other verdict means there is no
// number, whether the attempt failed, was skipped or was never made.
func TestHasReadingIsOnlyTrueForAMeasuredNumber(t *testing.T) {
	for _, verdict := range []Verdict{
		VerdictUnmeasured,
		VerdictMeasured,
		VerdictFailed,
		VerdictNotApplicable,
		VerdictUnsupported,
		VerdictNeedsCore,
	} {
		want := verdict == VerdictMeasured
		latency, ok := HandshakeResult{Verdict: verdict, Latency: 42 * time.Millisecond}.HasReading()
		if ok != want {
			t.Errorf("握手 %v: HasReading = %v，want %v", verdict, ok, want)
		}
		if ok && latency != 42*time.Millisecond {
			t.Errorf("握手 %v: 读数 = %v，want 42ms", verdict, latency)
		}

		latency, ok = RelayResult{Verdict: verdict, Latency: 42 * time.Millisecond}.HasReading()
		if ok != want {
			t.Errorf("经节点 %v: HasReading = %v，want %v", verdict, ok, want)
		}
		if ok && latency != 42*time.Millisecond {
			t.Errorf("经节点 %v: 读数 = %v，want 42ms", verdict, latency)
		}
	}
}

func TestMeasureUnknownNodeIsAnError(t *testing.T) {
	session := newMeasureSession(t, []subscription.Node{
		{Name: "A", Type: "ss", Server: "203.0.113.1", Port: 8388},
	})
	if _, err := session.Measure(context.Background(), "missing"); err == nil {
		t.Fatal("不存在的节点应当报错")
	}
	if _, err := session.Measure(context.Background(), ""); err == nil {
		t.Fatal("空节点名应当报错")
	}
}

func newMeasureSessionWithResolution(t *testing.T, nodes []subscription.Node, resolution subscription.NameResolution) *Session {
	t.Helper()
	dir := t.TempDir()
	session, err := NewSession(Options{
		Backend: &fakeBackend{},
		Spec: backend.Spec{
			DataDir:    dir,
			Listen:     "127.0.0.1",
			Port:       7890,
			Nodes:      nodes,
			Resolution: resolution,
			Selected:   nodes[0].Name,
		},
		RuntimeConfigPath: filepath.Join(dir, "runtime.yaml"),
	})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	return session
}

func TestMeasureHandshakeUsesHostsChain(t *testing.T) {
	_, host, port := listenLocal(t)
	session := newMeasureSessionWithResolution(t, []subscription.Node{
		{Name: "CHAINED", Type: "ss", Server: "old-entry.invalid", Port: port},
	}, subscription.NameResolution{Hosts: map[string]any{
		"old-entry.invalid": "middle.invalid",
		"middle.invalid":    host,
	}})

	result, err := session.Measure(context.Background(), "CHAINED")
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if result.Handshake.Verdict != VerdictMeasured {
		t.Fatalf("握手应当按 hosts 链拨到本地监听器，实际 %v（%v）", result.Handshake.Verdict, result.Handshake.Err)
	}
	if result.Handshake.Latency < 0 || result.Handshake.Latency > probe.HandshakeTimeout {
		t.Fatalf("握手耗时异常: %v", result.Handshake.Latency)
	}
}
