// Package backend is the seam between onehop's UI and whatever proxy engine
// actually runs underneath.
//
// v1 ships exactly one implementation (mihomo) but nothing in the TUI or the
// CLI knows that: a future sing-box backend only has to satisfy these two
// interfaces.
package backend

import (
	"context"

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
	// Selected is the node the PROXY group starts on.
	Selected string
	// ControllerPort is the loopback port of the engine's control API.
	ControllerPort int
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
