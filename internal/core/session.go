// Package core ties a backend to onehop's own state: which node is selected,
// what is running, and what to clean up afterwards.
//
// The TUI never touches a backend directly. It asks a Session, which keeps the
// "one instance at a time" rule in a single place.
package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"onehop/internal/backend"
	"onehop/internal/state"
	"onehop/internal/subscription"
)

// Options configures a Session.
type Options struct {
	Backend backend.Backend
	Spec    backend.Spec
	// RuntimeConfigPath is deleted when the session stops, because it holds
	// node credentials.
	RuntimeConfigPath string
	// RelayTarget is the 测试目标: the URL the core requests through a node when
	// measuring 经节点延迟. Empty means DefaultRelayTarget.
	RelayTarget string
	// RelayTimeout bounds one 经节点延迟 measurement. Zero or negative means
	// DefaultRelayTimeout.
	RelayTimeout time.Duration
}

// Session owns at most one running backend instance.
type Session struct {
	backend backend.Backend
	spec    backend.Spec
	runtime string
	// relayTarget and relayTimeout are resolved once, here, so neither the CLI
	// nor the UI can forget a default and measure something else.
	relayTarget  string
	relayTimeout time.Duration

	mu       sync.Mutex
	instance backend.Instance
	selected string
	// trafficCancel cancels the 实时流量 observation currently attached to the
	// running core, if any. It lives here so stopping or replacing the core
	// silences the old stream even if the UI is slow to cancel its side.
	trafficCancel context.CancelFunc
	// trafficWait is the wait seam for the 实时流量 reconnect backoff.
	// Production waits on real time; tests replace it so no test sleeps for
	// seconds. It is unexported and never part of the public interface.
	trafficWait trafficWait
}

// NewSession validates options and returns an idle session.
func NewSession(opts Options) (*Session, error) {
	if opts.Backend == nil {
		return nil, errors.New("backend 为空")
	}
	if len(opts.Spec.Nodes) == 0 {
		return nil, errors.New("没有可用节点")
	}
	if opts.RuntimeConfigPath == "" {
		return nil, errors.New("运行配置路径为空")
	}
	if opts.RelayTarget == "" {
		opts.RelayTarget = DefaultRelayTarget
	}
	if opts.RelayTimeout <= 0 {
		opts.RelayTimeout = DefaultRelayTimeout
	}
	return &Session{
		backend:      opts.Backend,
		spec:         opts.Spec,
		runtime:      opts.RuntimeConfigPath,
		relayTarget:  opts.RelayTarget,
		relayTimeout: opts.RelayTimeout,
		selected:     opts.Spec.Selected,
		trafficWait:  realTrafficWait{},
	}, nil
}

// Nodes returns the flattened node list.
func (s *Session) Nodes() []subscription.Node { return s.spec.Nodes }

// Spec returns the backend spec in use.
func (s *Session) Spec() backend.Spec { return s.spec }

// Selected returns the node onehop believes is active.
func (s *Session) Selected() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.selected
}

// Running reports whether a backend instance is up.
func (s *Session) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.instance != nil
}

// State is a snapshot for rendering.
type State struct {
	Running   bool
	Node      string
	ProxyAddr string
	PID       int
	LogPath   string
}

// State snapshots the session for the UI.
func (s *Session) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := State{Running: s.instance != nil, Node: s.selected}
	if s.instance == nil {
		return out
	}
	out.ProxyAddr = s.instance.ProxyAddr()
	if process, ok := s.instance.(backend.Process); ok {
		out.PID = process.PID()
		out.LogPath = process.LogPath()
	}
	return out
}

// Start brings the backend up on node. It is an error if something is already
// running: callers that want to move use Switch or Restart.
func (s *Session) Start(ctx context.Context, node string) error {
	s.mu.Lock()
	if s.instance != nil {
		s.mu.Unlock()
		return fmt.Errorf("内核已在运行，请先停止")
	}
	if node == "" {
		node = s.selected
	}
	if node == "" {
		node = s.spec.Nodes[0].Name
	}
	spec := s.spec
	spec.Selected = node
	s.mu.Unlock()

	// The control API is loopback-only and single-use per start, so its port
	// and secret are minted fresh every time rather than reused across
	// restarts (a stale port may have been taken in the meantime).
	if spec.ControllerPort == 0 {
		port, err := FreePortExcept(spec.Port)
		if err != nil {
			return fmt.Errorf("无法分配 controller 端口: %w", err)
		}
		spec.ControllerPort = port
	}
	if spec.DNSPort == 0 {
		port, err := FreePortExcept(spec.Port, spec.ControllerPort)
		if err != nil {
			return fmt.Errorf("无法分配 DNS 端口: %w", err)
		}
		spec.DNSPort = port
	}
	if spec.Secret == "" {
		secret, err := RandomSecret()
		if err != nil {
			return err
		}
		spec.Secret = secret
	}

	instance, err := s.backend.Start(ctx, spec)
	if err != nil {
		return err
	}

	s.mu.Lock()
	s.instance = instance
	s.selected = node
	s.mu.Unlock()
	return nil
}

// Switch moves the running core to another node through its control API; the
// core is not restarted.
func (s *Session) Switch(node string) error {
	s.mu.Lock()
	instance := s.instance
	s.mu.Unlock()

	if instance == nil {
		return errors.New("内核未运行，无法切换")
	}
	if node == "" {
		return errors.New("节点名为空")
	}
	if err := instance.Select(node); err != nil {
		return err
	}

	s.mu.Lock()
	s.selected = node
	s.mu.Unlock()
	return nil
}

// Stop shuts the backend down and removes the credential-bearing runtime
// config. It is safe to call when nothing is running.
func (s *Session) Stop(ctx context.Context) error {
	s.mu.Lock()
	instance := s.instance
	s.instance = nil
	// The observation belongs to the core going away: cancel it before Stop
	// blocks, so no late sample describes a core that is no longer running.
	s.cancelTrafficLocked()
	s.mu.Unlock()

	var err error
	if instance != nil {
		err = instance.Stop(ctx)
	}
	// The generated config embeds node passwords, so it never outlives the run.
	if removeErr := state.RemoveFile(s.runtime); removeErr != nil && err == nil {
		err = removeErr
	}
	return err
}

// Restart stops and starts, landing on node.
func (s *Session) Restart(ctx context.Context, node string) error {
	if err := s.Stop(ctx); err != nil {
		return err
	}
	if node == "" {
		node = s.Selected()
	}
	return s.Start(ctx, node)
}

// cancelTrafficLocked cancels the current 实时流量 observation, if any. The
// caller must hold s.mu.
func (s *Session) cancelTrafficLocked() {
	if s.trafficCancel == nil {
		return
	}
	s.trafficCancel()
	s.trafficCancel = nil
}
