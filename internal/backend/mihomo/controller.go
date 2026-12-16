package mihomo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	// delayMaxTimeoutMS is the largest timeout the delay endpoint accepts: the
	// core parses it as a 16-bit signed integer, so anything above is a 400.
	delayMaxTimeoutMS = 32767
	// delayMargin is how much longer the HTTP layer waits than the core itself
	// does. Without it a probe whose budget matches the client's timeout races the
	// core and reports a slow core as a client timeout.
	delayMargin = 2 * time.Second
)

// controller talks to mihomo's REST API on the loopback interface.
type controller struct {
	baseURL string
	secret  string
	client  *http.Client
	// clock is the wait seam for the 实时流量 silence window. Production uses
	// the wall clock; tests replace it so a three-second silence can be proven
	// without waiting three seconds.
	clock trafficClock
}

func newController(port int, secret string) *controller {
	return &controller{
		// Hard-coded loopback: the control API must never be reachable off-box.
		baseURL: fmt.Sprintf("http://127.0.0.1:%d", port),
		secret:  secret,
		client:  &http.Client{Timeout: 5 * time.Second},
		clock:   realTrafficClock{},
	}
}

func (c *controller) request(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	return c.client.Do(req)
}

// waitReady polls GET /version until the engine answers or the deadline passes.
func (c *controller) waitReady(ctx context.Context, deadline time.Duration, exited func() error) error {
	end := time.Now().Add(deadline)
	pollClient := &http.Client{Timeout: 1500 * time.Millisecond}
	for time.Now().Before(end) {
		if err := exited(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/version", nil)
		if err == nil {
			if c.secret != "" {
				req.Header.Set("Authorization", "Bearer "+c.secret)
			}
			resp, err := pollClient.Do(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return nil
				}
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return errors.New("等待 mihomo controller 就绪超时")
}

// measureDelay asks the core to send one request through node to target and
// reports how long the core measured, so no protocol detail crosses the seam.
//
// The endpoint is GET /proxies/<name>/delay?url=<target>&timeout=<ms>; the name
// travels as one escaped path segment, so names containing "/", "#" or "%" need
// no special handling here. The expected-status parameter is deliberately left
// out: with none, the core counts any HTTP answer as success, which is what "the
// node works" means for this reading.
func (c *controller) measureDelay(ctx context.Context, node, target string, timeout time.Duration) (time.Duration, error) {
	endpoint := c.baseURL + "/proxies/" + url.PathEscape(node) + "/delay" +
		"?url=" + url.QueryEscape(target) + "&timeout=" + strconv.Itoa(delayTimeoutMS(timeout))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, err
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}

	resp, err := delayClient(timeout).Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode != http.StatusOK {
		return 0, delayFailure(resp.StatusCode, body)
	}

	var payload struct {
		Delay int `json:"delay"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.Delay <= 0 {
		return 0, errors.New("内核返回的延迟无法解析")
	}
	return time.Duration(payload.Delay) * time.Millisecond, nil
}

// delayClient is the HTTP client for one delay probe. Its timeout follows the
// probe's own budget instead of the controller's fixed default, so the HTTP
// layer can never give up before the core does.
func delayClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: time.Duration(delayTimeoutMS(timeout))*time.Millisecond + delayMargin}
}

// delayTimeoutMS turns a probe budget into the whole milliseconds the delay
// endpoint takes, clamped to what the core can parse. A budget above the clamp
// simply means the core gives up earlier than asked.
func delayTimeoutMS(timeout time.Duration) int {
	ms := int(timeout / time.Millisecond)
	if ms < 1 {
		ms = 1
	}
	if ms > delayMaxTimeoutMS {
		ms = delayMaxTimeoutMS
	}
	return ms
}

// delayFailure explains a non-200 delay response. The core's own message wins
// when it sent one, so its wording reaches the 状态栏; otherwise the status code
// picks the reason.
func delayFailure(status int, body []byte) error {
	var payload struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err == nil && payload.Message != "" {
		return errors.New(payload.Message)
	}
	switch status {
	case http.StatusGatewayTimeout:
		return errors.New("超时")
	case http.StatusServiceUnavailable:
		return errors.New("连接失败")
	case http.StatusNotFound:
		return errors.New("节点未在内核中注册")
	case http.StatusBadRequest:
		return errors.New("内核拒绝了延迟请求的参数")
	default:
		return fmt.Errorf("HTTP %d", status)
	}
}

// selectNode points the PROXY selector at node.
func (c *controller) selectNode(ctx context.Context, group, node string) error {
	payload, err := json.Marshal(map[string]string{"name": node})
	if err != nil {
		return err
	}
	resp, err := c.request(ctx, http.MethodPut, "/proxies/"+url.PathEscape(group), bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("切换节点失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("切换节点失败: HTTP %d %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	return nil
}
