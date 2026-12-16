package mihomo

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"onehop/internal/backend"
)

const (
	// trafficSilence is how long the /traffic stream may stay quiet before the
	// current stream is treated as ended. The core pushes a sample every second,
	// idle included, so three missed samples mean the reading no longer
	// describes current traffic.
	trafficSilence = 3 * time.Second
)

// errTrafficSilence ends a 实时流量 stream that went quiet for too long. The
// connection may still be open; the session treats this exactly like a closed
// stream and decides what a stopped reading means.
var errTrafficSilence = errors.New("内核连续 3 秒没有推送流量样本")

// trafficClock is the wait seam for the silence window. The default reads the
// wall clock; tests supply timers they fire by hand, so no test sleeps for three
// seconds.
type trafficClock interface {
	After(time.Duration) <-chan time.Time
}

// realTrafficClock is the production clock.
type realTrafficClock struct{}

func (realTrafficClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// trafficClient is the HTTP client for the long-lived /traffic stream.
//
// It deliberately has no overall Timeout: that field bounds the whole exchange
// including the body, which for a stream means cutting a healthy connection
// after a few seconds. Silence is detected by the reader's own window instead.
// The shared request client keeps its five seconds for ordinary calls, so
// probes and node switches are unaffected by this stream's needs.
func trafficClient() *http.Client {
	return &http.Client{}
}

// trafficResponse is the outcome of the request that opens a /traffic stream.
type trafficResponse struct {
	resp *http.Response
	err  error
}

// discardTrafficResponse consumes the outcome of an abandoned request and
// closes its body. Its context was just cancelled, so Do returns promptly;
// draining it here keeps the request goroutine from outliving watchTraffic.
func discardTrafficResponse(responses <-chan trafficResponse) {
	if got := <-responses; got.resp != nil {
		got.resp.Body.Close()
	}
}

// watchTraffic streams the core's 实时流量 samples and hands each one to emit.
//
// It speaks the same plain HTTP chunked stream as the WebSocket endpoint, one
// JSON object per line; no Upgrade is requested and the usual Bearer header
// authenticates it. It returns when the stream ends, a sample cannot be parsed,
// the context is cancelled, or three seconds pass without a new sample. Parsing
// happens here so no protocol detail crosses the backend seam.
func (c *controller) watchTraffic(ctx context.Context, emit func(backend.TrafficSample)) error {
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, c.baseURL+"/traffic", nil)
	if err != nil {
		return err
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}

	clock := c.clock
	// The silence window covers the whole read, starting with the wait for the
	// response headers: a control API that accepts the connection but never
	// answers is as silent as one that stops sending samples. The request runs
	// on its own goroutine so the window can win while Do is still blocked.
	silence := clock.After(trafficSilence)

	responses := make(chan trafficResponse, 1)
	go func() {
		resp, err := trafficClient().Do(req)
		responses <- trafficResponse{resp: resp, err: err}
	}()

	var resp *http.Response
	select {
	case <-ctx.Done():
		cancel()
		discardTrafficResponse(responses)
		return ctx.Err()
	case <-silence:
		cancel()
		discardTrafficResponse(responses)
		return errTrafficSilence
	case got := <-responses:
		if got.err != nil {
			return got.err
		}
		resp = got.resp
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("流量流请求失败: HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	// A blocking read cannot also watch the silence window, so the lines come
	// from a reader goroutine and this loop is the one place that decides why
	// the stream ended. Closing stop and the body on return lets the reader
	// leave without leaking it.
	lines := make(chan trafficLine)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			select {
			case lines <- trafficLine{text: scanner.Text()}:
			case <-stop:
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case lines <- trafficLine{err: err}:
			case <-stop:
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-silence:
			return errTrafficSilence
		case line, ok := <-lines:
			if !ok {
				return nil
			}
			if line.err != nil {
				return line.err
			}
			sample, err := parseTrafficSample(line.text)
			if err != nil {
				return err
			}
			emit(sample)
			// A new sample restarts the window: only three seconds without one
			// means the stream is not giving current readings any more.
			silence = clock.After(trafficSilence)
		}
	}
}

// trafficLine is one line from the stream, or the read error that ended it.
type trafficLine struct {
	text string
	err  error
}

// parseTrafficSample turns one /traffic line into a sample.
//
// Rates are required; totals are optional and their presence is kept separate
// from their value, so a missing total stays missing instead of becoming 0. A
// broken or incomplete sample is an error for the whole stream: showing 0 would
// invent a reading the core never sent.
func parseTrafficSample(line string) (backend.TrafficSample, error) {
	var payload struct {
		Up        *int64 `json:"up"`
		Down      *int64 `json:"down"`
		UpTotal   *int64 `json:"upTotal"`
		DownTotal *int64 `json:"downTotal"`
	}
	if err := json.Unmarshal([]byte(line), &payload); err != nil {
		return backend.TrafficSample{}, fmt.Errorf("内核返回的流量样本无法解析: %w", err)
	}
	if payload.Up == nil || payload.Down == nil {
		return backend.TrafficSample{}, errors.New("内核返回的流量样本缺少速率")
	}
	if *payload.Up < 0 || *payload.Down < 0 ||
		(payload.UpTotal != nil && *payload.UpTotal < 0) ||
		(payload.DownTotal != nil && *payload.DownTotal < 0) {
		return backend.TrafficSample{}, errors.New("内核返回的流量样本为负数")
	}

	sample := backend.TrafficSample{
		UpRate:   uint64(*payload.Up),
		DownRate: uint64(*payload.Down),
	}
	if payload.UpTotal != nil {
		sample.UpTotal = backend.TrafficTotal{Bytes: uint64(*payload.UpTotal), Reported: true}
	}
	if payload.DownTotal != nil {
		sample.DownTotal = backend.TrafficTotal{Bytes: uint64(*payload.DownTotal), Reported: true}
	}
	return sample, nil
}
