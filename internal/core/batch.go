package core

import (
	"context"
	"sync"

	"onehop/internal/subscription"
)

// Batch concurrency.
//
// The two phases are capped separately because they cost different things: a
// handshake is one socket from this machine, while a 经节点延迟 makes the core
// open a real tunnel to a real node, and airports rate-limit what they see.
// These two numbers are the whole politeness budget of a 300-node sweep, so they
// are named constants rather than literals: tuning them is a decision, not an
// edit.
const (
	// HandshakeWorkers is how many 握手延迟 probes run at once.
	HandshakeWorkers = 16
	// RelayWorkers is how many 经节点延迟 measurements run at once.
	RelayWorkers = 4
)

// MeasureMany measures every named node and streams the results as they become
// final.
//
// It returns immediately: the work happens in the background, the channel is
// closed when the batch is over, and the caller reads it from its own loop. Each
// node is reported exactly once, by a Measurement that carries its own name —
// workers race, so the arrival order says nothing and must never be used to
// attribute a number to a row.
//
// The batch runs in two phases. 握手延迟 is measured for every node first,
// HandshakeWorkers at a time. A node whose handshake failed is then not asked of
// the core at all — measuring a dead address through a tunnel only produces a
// second, slower failure — and its relay verdict is VerdictNotApplicable: the
// metric says nothing about that node, exactly like a UDP 传输节点's handshake,
// and drawing it as a failure would blame the node twice for one reason.
// Everything else goes on to 经节点延迟, RelayWorkers at a time; that includes a
// UDP 传输节点, whose handshake is not applicable by construction but whose relay
// is the only thing that can be measured for it.
//
// Cancelling ctx stops the batch: no further node is started, the channel is
// closed, and a result that is already in hand is dropped rather than left
// blocking a worker on a send nobody will read.
//
// A name that is not in the node list is dropped, and a repeated name is measured
// once: the caller reads those names off this same list, so an unknown one only
// means the caller is out of sync, and there is nothing to measure.
func (s *Session) MeasureMany(ctx context.Context, names []string) <-chan Measurement {
	results := make(chan Measurement)
	targets := s.measureTargets(names)

	go func() {
		defer close(results)

		handshakes := make([]HandshakeResult, len(targets))
		forEachConcurrently(ctx, HandshakeWorkers, len(targets), func(ctx context.Context, index int) {
			handshake := s.measureHandshake(ctx, targets[index])
			handshakes[index] = handshake
			if handshake.Verdict != VerdictFailed {
				return
			}
			// A failed handshake ends this node's batch here: it never reaches
			// the relay phase, so its one Measurement says so.
			emit(ctx, results, Measurement{
				Node:      targets[index].Name,
				Handshake: handshake,
				Relay:     RelayResult{Verdict: VerdictNotApplicable},
			})
		})
		if ctx.Err() != nil {
			return
		}

		forEachConcurrently(ctx, RelayWorkers, len(targets), func(ctx context.Context, index int) {
			if handshakes[index].Verdict == VerdictFailed {
				return // phase 1 already reported this node
			}
			emit(ctx, results, Measurement{
				Node:      targets[index].Name,
				Handshake: handshakes[index],
				Relay:     s.measureRelay(ctx, targets[index]),
			})
		})
	}()

	return results
}

// measureTargets turns the caller's names into the nodes to measure, skipping
// names this session does not know and measuring repeats once.
//
// The node list is fixed when the session is created, so reading it needs no
// lock; only the running instance is mutable.
func (s *Session) measureTargets(names []string) []subscription.Node {
	seen := make(map[string]bool, len(names))
	targets := make([]subscription.Node, 0, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		if node, ok := s.findNode(name); ok {
			targets = append(targets, node)
		}
	}
	return targets
}

// forEachConcurrently calls fn for every index in [0, count) with at most
// workers calls in flight, and starts nothing new once ctx is done.
//
// The cap is a buffered channel and the waiting is a sync.WaitGroup: two
// primitives the standard library has always had, rather than a dependency
// pulled in for four lines. A token is taken before its goroutine starts, so the
// cap counts running work and not queued work.
//
// It does not return until every started call has finished, because its caller
// closes the results channel right after it returns and must not close it behind
// a worker that is still sending.
func forEachConcurrently(ctx context.Context, workers, count int, fn func(ctx context.Context, index int)) {
	if count <= 0 {
		return
	}
	if workers < 1 {
		workers = 1
	}
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	defer wg.Wait()

	for index := 0; index < count; index++ {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			// Nothing new starts; the calls already running notice the
			// cancellation themselves and the deferred Wait covers them.
			return
		}
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			defer func() { <-sem }()
			fn(ctx, index)
		}(index)
	}
}

// emit hands one result to the reader unless the batch was cancelled.
//
// The check is not only about blocking: a dial that was cut short by the
// cancellation comes back as an ordinary failure, and reporting that as a
// 握手失败 would blame the node for onehop's own Esc. Dropping the send also
// keeps a cancelled batch from leaking a worker on a channel nobody will drain.
func emit(ctx context.Context, results chan<- Measurement, result Measurement) {
	if ctx.Err() != nil {
		return
	}
	select {
	case results <- result:
	case <-ctx.Done():
	}
}
