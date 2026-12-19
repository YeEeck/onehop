// Package backend is the seam between onehop's UI and whatever proxy engine
// actually runs underneath.
//
// v1 ships exactly one implementation (mihomo) but nothing in the TUI or the
// CLI knows that: a future sing-box backend only has to satisfy these two
// interfaces.
package backend

import (
	"context"
	"time"

	"onehop/internal/subscription"
)

// Spec is what the user asked to run, expressed without reference to any
// engine's config format. A backend renders its own configuration from it.
type Spec struct {
	// DataDir is the private working directory for this run.
	DataDir string
	// Listen is the address the proxy port binds to.
	Listen string
	// Port is the mixed HTTP + SOCKS5 port.
	Port int
	// AllowLAN lets non-loopback clients reach the proxy.
	AllowLAN bool
	// Nodes is the full flattened node list.
	Nodes []subscription.Node
	// Resolution carries the subscription top-level hosts/dns that may affect
	// resolving node server names.
	Resolution subscription.NameResolution
	// Selected is the node the PROXY group starts on.
	Selected string
	// ControllerPort is the loopback port of the engine's control API.
	ControllerPort int
	// DNSPort is a loopback port reserved for a backend-internal DNS listener.
	// It is only used when Resolution requires it.
	DNSPort int
	// Secret authenticates that control API.
	Secret string
}

// Backend starts a proxy engine.
type Backend interface {
	// Name is a short identifier shown in the UI, e.g. "mihomo".
	Name() string
	// Start brings an engine up and returns once it is ready to proxy traffic.
	// On failure the returned error carries the engine's log tail.
	Start(ctx context.Context, spec Spec) (Instance, error)
}

// Instance is one running engine.
type Instance interface {
	// ProxyAddr is the host:port clients point at.
	ProxyAddr() string
	// Select switches the active node of the proxy selector group.
	Select(node string) error
	// Stop terminates the engine and waits for it to exit.
	Stop(ctx context.Context) error
}

// Process is an optional capability for backends that run as an OS process.
// The TUI uses it to report a PID and a log path under --keep; a backend
// without an OS process simply does not implement it.
type Process interface {
	PID() int
	LogPath() string
}

// Relay is an optional capability for backends that can measure 经节点延迟: how
// long the engine takes to send one request through a node to the 测试目标.
//
// It hangs off Instance, not off the required interfaces, because measuring a
// relay needs a core that is already running: there is nothing to ask before
// Start. A backend that cannot do it simply does not implement Relay, and the UI
// says 不支持 instead of turning onehop's own limit into a node failure.
//
// Measuring a relay does not change the selected node and does not restart
// anything: every node is registered in the running core, so any of them can be
// measured on demand.
type Relay interface {
	// MeasureRelay sends one request through node to target and reports how long
	// it took. timeout bounds that request as the engine understands it; ctx
	// cancels the call and must be honoured even though MeasureRelay is not
	// allowed to block on a node that never answers.
	MeasureRelay(ctx context.Context, node, target string, timeout time.Duration) (time.Duration, error)
}

// TrafficTotal is one direction's 累计流量: the bytes the engine reports having
// carried since this start. It is optional because older engines do not send
// it. A missing total is not zero, so Reported keeps "the engine did not send
// it" apart from "the engine sent 0"; the zero value means the engine did not
// report it.
type TrafficTotal struct {
	// Bytes is the engine's cumulative count since this start.
	Bytes uint64
	// Reported says whether the engine sent this total.
	Reported bool
}

// TrafficSample is one reading from a running engine's 实时流量 stream: the
// bytes per second crossing the whole proxy port in each direction, and how
// many bytes it has carried since the engine started.
//
// The totals are optional because older engines do not report them; a real
// zero is a reading like any other. The sample carries no UI state: whether it
// is current, interrupted or the first one is the session's business.
type TrafficSample struct {
	// UpRate and DownRate are bytes per second, as the engine reported them.
	UpRate   uint64
	DownRate uint64
	// UpTotal and DownTotal are the engine's cumulative bytes since this start.
	UpTotal   TrafficTotal
	DownTotal TrafficTotal
}

// Traffic is an optional capability for backends that can report the running
// engine's 实时流量: how many bytes per second the whole proxy port is carrying
// up and down, plus the engine's own totals since this start.
//
// It hangs off Instance for the same reason Relay does: there is no traffic to
// observe before Start. A backend that cannot do it simply does not implement
// Traffic, and the UI says 不支持 instead of treating it as a failure. The
// samples describe the whole proxy port, not one node, and are never smoothed
// or summed by onehop.
type Traffic interface {
	// WatchTraffic delivers the engine's samples to emit, one at a time, until
	// ctx is cancelled, the stream ends, or the engine sends something that
	// cannot be read; the returned error says which ended a broken stream.
	// emit is called from the calling goroutine, so callers need no locking of
	// their own. WatchTraffic does not retry: observing again is the session's
	// decision, made with a fresh call.
	WatchTraffic(ctx context.Context, emit func(TrafficSample)) error
}
