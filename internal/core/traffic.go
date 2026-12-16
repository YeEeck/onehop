package core

import (
	"context"
	"time"

	"onehop/internal/backend"
)

// TrafficState is what the 实时流量 reading currently says. It lives in the
// session, not in the backend sample: the backend only reports what the core
// sent, while the session knows whether that sample is still current.
type TrafficState uint8

const (
	// TrafficWaiting means the core is running and the stream is open, but no
	// sample has arrived yet.
	TrafficWaiting TrafficState = iota
	// TrafficLive means the reading is the core's latest sample.
	TrafficLive
	// TrafficInterrupted means a sample arrived before, but the stream ended (or
	// went quiet) so the reading no longer describes current traffic. The last
	// sample is kept.
	TrafficInterrupted
	// TrafficUnavailable means the stream failed before any sample arrived.
	TrafficUnavailable
	// TrafficUnsupported means the backend does not offer the optional 实时流量
	// capability at all.
	TrafficUnsupported
)

// TrafficSample is the raw sample the running core sent: bytes per second in
// each direction and the engine's optional cumulative bytes. It is the
// backend's own sample type, re-exported so a session consumer sees the whole
// reading through this package.
type TrafficSample = backend.TrafficSample

// TrafficTotal is one direction's optional 累计流量 in a TrafficSample.
type TrafficTotal = backend.TrafficTotal

// TrafficUpdate is one state of the 实时流量 reading handed to the UI.
type TrafficUpdate struct {
	State TrafficState
	// Sample is the latest sample the core gave. It is meaningful only when
	// State is TrafficLive or TrafficInterrupted.
	Sample TrafficSample
}

// trafficRetryInitial is the pause before reconnecting after a failed
// 实时流量 stream. Production backs off from here up to trafficRetryMax; a new
// sample puts the wait back to this first step.
const trafficRetryInitial = time.Second

// trafficRetryMax is the longest pause between 实时流量 reconnect attempts.
const trafficRetryMax = 10 * time.Second

// nextTrafficBackoff doubles the pause after another failed 实时流量 stream,
// capped at trafficRetryMax. Starting from trafficRetryInitial the waits are
// 1s, 2s, 4s, 8s, then 10s for every later failure.
func nextTrafficBackoff(backoff time.Duration) time.Duration {
	if doubled := backoff * 2; doubled < trafficRetryMax {
		return doubled
	}
	return trafficRetryMax
}

// trafficWait is the wait seam for the 实时流量 reconnect backoff. Production
// waits on real time; tests fire the wait by hand so no test sleeps for
// seconds. It lives on Session and is never part of the public interface.
type trafficWait interface {
	// Wait blocks until d has passed or ctx ends, and reports whether the wait
	// completed. A cancelled wait must return false promptly.
	Wait(ctx context.Context, d time.Duration) bool
}

// realTrafficWait is the production wait.
type realTrafficWait struct{}

func (realTrafficWait) Wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// WatchTraffic starts observing the running core's 实时流量 and returns a
// channel of states. It returns at once; cancelling ctx stops the observation
// and closes the channel.
//
// The observation belongs to the instance that was running when WatchTraffic
// was called: a later stop, restart or newer observation cancels it, and its
// late updates are dropped. A backend without the optional capability is not an
// error: the first update says 不支持 and the channel closes without ever
// entering 等待.
//
// A stream that ends before any sample produces 不可用; one that ends after a
// sample produces 采样中断 carrying the last sample. While the observation is
// still wanted it reconnects on its own, keeping 不可用 or 采样中断 on screen
// until a new sample silently turns the reading 实时 again. The channel stays
// open until the observation ends; the backend's 不支持 is never retried.
func (s *Session) WatchTraffic(ctx context.Context) <-chan TrafficUpdate {
	updates := make(chan TrafficUpdate)

	s.mu.Lock()
	instance := s.instance
	s.cancelTrafficLocked()
	if instance == nil {
		s.mu.Unlock()
		close(updates)
		return updates
	}
	wait := s.trafficWait
	observed, cancel := context.WithCancel(ctx)
	s.trafficCancel = cancel
	s.mu.Unlock()

	go func() {
		defer close(updates)
		defer cancel()

		traffic, ok := instance.(backend.Traffic)
		if !ok {
			sendTrafficUpdate(observed, updates, TrafficUpdate{State: TrafficUnsupported})
			return
		}
		if !sendTrafficUpdate(observed, updates, TrafficUpdate{State: TrafficWaiting}) {
			return
		}

		var (
			last    backend.TrafficSample
			seen    bool
			state   = TrafficWaiting
			backoff = trafficRetryInitial
		)
		for {
			_ = traffic.WatchTraffic(observed, func(sample backend.TrafficSample) {
				last = sample
				seen = true
				// A fresh sample proves the core is answering again, so a later
				// failure starts the backoff from its first step.
				backoff = trafficRetryInitial
				if sendTrafficUpdate(observed, updates, TrafficUpdate{State: TrafficLive, Sample: sample}) {
					state = TrafficLive
				}
			})
			if observed.Err() != nil {
				// Cancelled observations say nothing; the reader is already gone
				// or a newer observation has taken over.
				return
			}

			switch {
			case seen && state != TrafficInterrupted:
				if !sendTrafficUpdate(observed, updates, TrafficUpdate{State: TrafficInterrupted, Sample: last}) {
					return
				}
				state = TrafficInterrupted
			case !seen && state != TrafficUnavailable:
				if !sendTrafficUpdate(observed, updates, TrafficUpdate{State: TrafficUnavailable}) {
					return
				}
				state = TrafficUnavailable
			}

			if !wait.Wait(observed, backoff) {
				return
			}
			if observed.Err() != nil {
				return
			}
			backoff = nextTrafficBackoff(backoff)
		}
	}()
	return updates
}

// sendTrafficUpdate hands one state to the reader unless the observation was
// cancelled first. A cancelled observation's late state must never reach the
// screen, even if the reader is still listening.
func sendTrafficUpdate(ctx context.Context, updates chan<- TrafficUpdate, update TrafficUpdate) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case updates <- update:
		return true
	case <-ctx.Done():
		return false
	}
}
