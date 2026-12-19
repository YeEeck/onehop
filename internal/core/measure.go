package core

import (
	"context"
	"fmt"
	"time"

	"onehop/internal/backend"
	"onehop/internal/probe"
	"onehop/internal/subscription"
)

const (
	// DefaultRelayTarget is the 测试目标 used when the caller does not name one.
	// google's generate_204 answers with an empty 204, so the number this produces
	// is comparable with what other Clash clients show.
	DefaultRelayTarget = "https://www.google.com/generate_204"
	// DefaultRelayTimeout bounds one 经节点延迟 measurement when the caller does
	// not choose a budget.
	DefaultRelayTimeout = 5 * time.Second
)

// Verdict classifies one measurement attempt.
type Verdict uint8

const (
	// VerdictUnmeasured is the zero value: nothing has been measured yet.
	VerdictUnmeasured Verdict = iota
	// VerdictMeasured means the attempt produced a usable number.
	VerdictMeasured
	// VerdictFailed means the attempt was made and failed.
	VerdictFailed
	// VerdictNotApplicable means the measurement says nothing about this node,
	// so there is nothing to report either way. Two cases reach it: a UDP
	// 传输节点, which has no TCP handshake to time, and a 经节点延迟 that a batch
	// skipped because the node's handshake had already failed. Neither is a
	// failure and neither is drawn as one.
	VerdictNotApplicable
	// VerdictUnsupported means the running core cannot measure this metric at
	// all: the backend does not offer the optional capability. No change of
	// circumstances turns it into a number. Only 经节点延迟 can report it; a
	// handshake never depends on the backend.
	VerdictUnsupported
	// VerdictNeedsCore means the metric needs a running core and none was up, so
	// the attempt was skipped instead of being made and failing. Only 经节点延迟
	// can report it.
	VerdictNeedsCore
)

// HandshakeResult is the outcome of measuring 握手延迟: how long a TCP
// connection from this machine to the node's server:port takes, DNS resolution
// included. It never needs a running core.
type HandshakeResult struct {
	Verdict Verdict
	// Latency is how long the handshake took. It is meaningful only when
	// Verdict is VerdictMeasured.
	Latency time.Duration
	// Err is why the attempt failed. It is meaningful only when Verdict is
	// VerdictFailed, and is then exactly one of probe.ErrResolveFailed,
	// probe.ErrTimeout or probe.ErrDialFailed.
	Err error
}

// RelayResult is the outcome of measuring 经节点延迟: how long the core takes to
// send one request through the node to the 测试目标.
//
// Unlike a handshake it needs a running core, so "no number yet" has more than
// one reason, and each reason is kept apart: the metric may simply not have been
// measured, the core may be stopped, or the backend may be unable to measure it
// at all. Reporting any of those as a failure would blame the node for something
// that is not about the node.
type RelayResult struct {
	Verdict Verdict
	// Latency is the core-measured round trip. It is meaningful only when
	// Verdict is VerdictMeasured.
	Latency time.Duration
	// Err is why the core's attempt failed, in the core's own words where it gave
	// any. It is meaningful only when Verdict is VerdictFailed.
	Err error
}

// HasReading reports the number this result carries, if it carries one.
//
// Only VerdictMeasured does: every other verdict means the attempt produced no
// usable number, whether because it failed, was skipped, or was never made. The
// predicate lives here rather than at the call site so that "has a number" means
// the same thing to the list, the status line and the ordering.
func (r HandshakeResult) HasReading() (time.Duration, bool) {
	if r.Verdict != VerdictMeasured {
		return 0, false
	}
	return r.Latency, true
}

// HasReading reports the number this result carries, if it carries one.
func (r RelayResult) HasReading() (time.Duration, bool) {
	if r.Verdict != VerdictMeasured {
		return 0, false
	}
	return r.Latency, true
}

// Measurement is everything onehop has measured for a single node.
//
// It is a struct with one field per metric rather than a single number, so that
// a further metric can be added without changing how callers store or render
// it.
type Measurement struct {
	// Node is the node these results belong to.
	Node string
	// Handshake is the TCP handshake latency result, which never needs a core.
	Handshake HandshakeResult
	// Relay is the 经节点延迟 result, which does.
	Relay RelayResult
}

// Measure measures one node by name.
//
// The caller passes a name, not a node: the session is the only place that owns
// the node list, and a name keeps pointing at the same node while the UI
// filters or reorders its rows.
//
// Both metrics are attempted on every call, and each carries its own verdict:
// the handshake never depends on the core, so a stopped core leaves it intact
// and only marks the relay as unmeasured. The error is reserved for a name that
// is not in the list, which means the caller is out of sync; it never reports a
// failed measurement, since that is what the two results carry.
func (s *Session) Measure(ctx context.Context, node string) (Measurement, error) {
	target, ok := s.findNode(node)
	if !ok {
		return Measurement{}, fmt.Errorf("没有名为 %q 的节点", node)
	}

	return Measurement{
		Node:      target.Name,
		Handshake: s.measureHandshake(ctx, target),
		Relay:     s.measureRelay(ctx, target),
	}, nil
}

// measureHandshake times one TCP handshake to target from this machine.
func (s *Session) measureHandshake(ctx context.Context, target subscription.Node) HandshakeResult {
	// A UDP 传输节点 has no TCP handshake, so there is nothing to time and
	// nothing to fail.
	if probe.IsUDPTransport(target.Type) {
		return HandshakeResult{Verdict: VerdictNotApplicable}
	}
	// The probe runs without a core, but it should dial the same target the
	// core's hosts middleware would: follow the subscription hosts chain first.
	server := s.spec.Resolution.ResolveServer(target.Server)
	latency, err := probe.Handshake(ctx, server, target.Port, probe.HandshakeTimeout)
	if err != nil {
		return HandshakeResult{Verdict: VerdictFailed, Err: err}
	}
	return HandshakeResult{Verdict: VerdictMeasured, Latency: latency}
}

// measureRelay asks the running core to time one request through target to the
// 测试目标.
//
// A stopped core is neither an error nor a failure: there was nothing to ask, so
// the call is skipped instead of handed to the backend. That is what keeps
// measuring a node from starting a core, and it is why this verdict is
// VerdictNeedsCore rather than a measurement that failed.
func (s *Session) measureRelay(ctx context.Context, target subscription.Node) RelayResult {
	s.mu.Lock()
	instance := s.instance
	s.mu.Unlock()

	if instance == nil {
		return RelayResult{Verdict: VerdictNeedsCore}
	}
	relay, ok := instance.(backend.Relay)
	if !ok {
		return RelayResult{Verdict: VerdictUnsupported}
	}
	latency, err := relay.MeasureRelay(ctx, target.Name, s.relayTarget, s.relayTimeout)
	if err != nil {
		return RelayResult{Verdict: VerdictFailed, Err: err}
	}
	return RelayResult{Verdict: VerdictMeasured, Latency: latency}
}

// findNode looks a node up by name. The node list is fixed when the session is
// created, so no lock is needed here.
func (s *Session) findNode(name string) (subscription.Node, bool) {
	if name == "" {
		return subscription.Node{}, false
	}
	for _, node := range s.spec.Nodes {
		if node.Name == name {
			return node, true
		}
	}
	return subscription.Node{}, false
}
