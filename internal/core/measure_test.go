package core

import (
	"context"
	"net"
	"path/filepath"
	"strconv"
	"testing"

	"onehop/internal/backend"
	"onehop/internal/probe"
	"onehop/internal/subscription"
)

// newMeasureSession builds a session on the given nodes with no core running.
func newMeasureSession(t *testing.T, nodes []subscription.Node) *Session {
	t.Helper()
	dir := t.TempDir()
	session, err := NewSession(Options{
		Backend: &fakeBackend{},
		Spec: backend.Spec{
			DataDir:  dir,
			Listen:   "127.0.0.1",
			Port:     7890,
			Nodes:    nodes,
			Selected: nodes[0].Name,
		},
		RuntimeConfigPath: filepath.Join(dir, "runtime.yaml"),
	})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	return session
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
	if result.Handshake.Latency <= 0 {
		t.Fatalf("握手耗时应当是正数，实际 %v", result.Handshake.Latency)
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
