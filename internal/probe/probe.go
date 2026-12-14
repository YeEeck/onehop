// Package probe measures how reachable a node is from this machine without
// involving the engine.
//
// Everything here is a pure function: no state, no engine knowledge, nothing to
// wire up before it works. That is what lets the handshake latency column keep
// working when a different backend runs underneath, and what makes the numbers
// available before the core is ever started.
package probe

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"
)

// HandshakeTimeout bounds one handshake measurement. It is deliberately short:
// a node that takes longer than this to complete a TCP handshake is not a node
// anyone wants to pick.
const HandshakeTimeout = 3 * time.Second

// The three portable ways a handshake can fail.
//
// These are sentinels rather than wrapped OS errors on purpose. Classifying by
// errno would tie the report to one platform, and the user only ever needs to
// know which of these three happened.
var (
	// ErrResolveFailed means the node's server name never became an address.
	ErrResolveFailed = errors.New("解析失败")
	// ErrTimeout means the handshake did not finish in time.
	ErrTimeout = errors.New("超时")
	// ErrDialFailed means the connection attempt was made and rejected, or
	// otherwise failed for a reason that is not about time.
	ErrDialFailed = errors.New("连接失败")
)

// Handshake dials server:port once over TCP and reports how long the three-way
// handshake took, DNS resolution included.
//
// The returned error is exactly one of ErrResolveFailed, ErrTimeout or
// ErrDialFailed; the duration is only valid when the error is nil. There is no
// warm-up and no retry: a second attempt is a second real connection, and the
// user asks for one by pressing the key again.
func Handshake(ctx context.Context, server string, port int, timeout time.Duration) (time.Duration, error) {
	address := net.JoinHostPort(server, strconv.Itoa(port))
	dialer := &net.Dialer{Timeout: timeout}

	start := time.Now()
	conn, err := dialer.DialContext(ctx, "tcp", address)
	elapsed := time.Since(start)
	if err != nil {
		return 0, classify(err)
	}
	// The handshake is over; nothing is sent over this connection.
	_ = conn.Close()
	return elapsed, nil
}

// classify maps a dial error onto the three portable sentinels above.
func classify(err error) error {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		// A name that never resolved is a resolution problem even when the
		// resolver itself timed out: calling that "超时" would blame the node
		// for a broken resolver.
		return ErrResolveFailed
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return ErrTimeout
	}
	return ErrDialFailed
}

// udpOnlyTypes are the node types whose only transport is UDP/QUIC (checked
// against mihomo v1.19.35). A TCP handshake to one of these says nothing about
// whether the node works, so such a node is reported as not applicable instead
// of showing a timeout that would read as a dead node.
//
// This list is the single deliberate exception to onehop's rule that it knows
// no protocol details. It is worth the exception because the alternative — a
// permanent, believable "✗" beside every hysteria2 node — is worse than one
// list that occasionally needs a new entry. Anything not listed is still dialed
// normally (fail open), so a new protocol costs one wasted probe rather than a
// silent wrong answer.
var udpOnlyTypes = []string{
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

// IsUDPTransport reports whether a type of node has no TCP transport at all,
// which makes a TCP handshake meaningless for it.
//
// Unknown types answer false. Failing open costs one wasted probe; failing
// closed would quietly hide a working node.
func IsUDPTransport(nodeType string) bool {
	want := strings.ToLower(strings.TrimSpace(nodeType))
	if want == "" {
		return false
	}
	for _, known := range udpOnlyTypes {
		if known == want {
			return true
		}
	}
	return false
}
