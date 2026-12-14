package probe

import (
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"
)

// listenLocal opens a listener on a random loopback port and returns it with
// the host and port a probe should dial.
func listenLocal(t *testing.T) (net.Listener, string, int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("无法在本机监听: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	// Accept so the handshake is always completed by a real peer.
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

func TestHandshakeMeasuresLocalListener(t *testing.T) {
	_, host, port := listenLocal(t)

	latency, err := Handshake(context.Background(), host, port, HandshakeTimeout)
	if err != nil {
		t.Fatalf("本机监听器应当可以握手: %v", err)
	}
	// A loopback handshake can legitimately measure zero when the clock ticks
	// coarser than the dial, so this is a range, not a positive number.
	if latency < 0 {
		t.Fatalf("握手耗时不应是负数，实际 %v", latency)
	}
	if latency > HandshakeTimeout {
		t.Fatalf("握手耗时不应超过超时值 %v，实际 %v", HandshakeTimeout, latency)
	}
}

func TestHandshakeReportsDialFailure(t *testing.T) {
	listener, host, port := listenLocal(t)
	listener.Close()

	_, err := Handshake(context.Background(), host, port, HandshakeTimeout)
	if !errors.Is(err, ErrDialFailed) {
		t.Fatalf("已关闭的端口应当得到连接失败，实际 %v", err)
	}
}

func TestHandshakeReportsTimeout(t *testing.T) {
	// 203.0.113.0/24 is TEST-NET-3: reserved, so no host answers there and the
	// SYN is simply never answered.
	timeout := 200 * time.Millisecond
	start := time.Now()
	_, err := Handshake(context.Background(), "203.0.113.1", 8388, timeout)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("不可路由的地址应当得到超时，实际 %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("超时应当很快返回，实际用了 %v", elapsed)
	}
}

func TestHandshakeReportsResolveFailure(t *testing.T) {
	// The .invalid TLD is reserved by RFC 6761 and must never resolve, so this
	// fails without touching the network.
	_, err := Handshake(context.Background(), "onehop-probe.invalid", 443, 1500*time.Millisecond)
	if !errors.Is(err, ErrResolveFailed) {
		t.Fatalf("不存在的域名应当得到解析失败，实际 %v", err)
	}
}

func TestHandshakeTimeoutIsThreeSeconds(t *testing.T) {
	if HandshakeTimeout != 3*time.Second {
		t.Fatalf("握手超时应当是 3 秒，实际 %v", HandshakeTimeout)
	}
}

func TestIsUDPTransportRecognisesUDPOnlyTypes(t *testing.T) {
	types := []string{
		"hysteria",
		"hysteria2",
		"tuic",
		"shadowquic",
		"masque",
		"trusttunnel",
		"wireguard",
		"zerotier",
		"openvpn",
		"tailscale",
		"easytier",
	}
	for _, nodeType := range types {
		if !IsUDPTransport(nodeType) {
			t.Errorf("%s 应当被判定为 UDP 传输节点", nodeType)
		}
	}
}

func TestIsUDPTransportFailsOpenForUnlistedTypes(t *testing.T) {
	// Everything not on the list must still be dialed: an unknown protocol
	// costs one wasted probe instead of a silently hidden node.
	types := []string{
		"ss", "ssr", "vmess", "vless", "trojan", "socks5", "http", "snell",
		"anytls", "sometime-new-protocol", "",
	}
	for _, nodeType := range types {
		if IsUDPTransport(nodeType) {
			t.Errorf("%q 不在名单里，应当照常尝试 TCP 握手", nodeType)
		}
	}
}

func TestIsUDPTransportIgnoresCaseAndSpace(t *testing.T) {
	if !IsUDPTransport("  Hysteria2 ") {
		t.Error("大小写与首尾空白不应影响判定")
	}
}
