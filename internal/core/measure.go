package core

import (
	"context"
	"fmt"
	"time"

	"onehop/internal/probe"
	"onehop/internal/subscription"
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
	// so there is nothing to report either way.
	VerdictNotApplicable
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

// Measurement is everything onehop has measured for a single node.
//
// It is a struct with one field per metric rather than a single number, so that
// a further metric can be added without changing how callers store or render
// it.
type Measurement struct {
	// Node is the node these results belong to.
	Node string
	// Handshake is the TCP handshake latency result.
	Handshake HandshakeResult
}

// Measure measures one node by name.
//
// The caller passes a name, not a node: the session is the only place that owns
// the node list, and a name keeps pointing at the same node while the UI
// filters or reorders its rows.
//
// The error is reserved for a name that is not in the list, which means the
// caller is out of sync; it never reports a failed measurement, since that is
// what Measurement.Handshake carries.
func (s *Session) Measure(ctx context.Context, node string) (Measurement, error) {
	target, ok := s.findNode(node)
	if !ok {
		return Measurement{}, fmt.Errorf("没有名为 %q 的节点", node)
	}

	out := Measurement{Node: target.Name}
	// A UDP 传输节点 has no TCP handshake, so there is nothing to time and
	// nothing to fail.
	if probe.IsUDPTransport(target.Type) {
		out.Handshake = HandshakeResult{Verdict: VerdictNotApplicable}
		return out, nil
	}

	latency, err := probe.Handshake(ctx, target.Server, target.Port, probe.HandshakeTimeout)
	if err != nil {
		out.Handshake = HandshakeResult{Verdict: VerdictFailed, Err: err}
		return out, nil
	}
	out.Handshake = HandshakeResult{Verdict: VerdictMeasured, Latency: latency}
	return out, nil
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
