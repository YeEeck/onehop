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
	"time"
)

// controller talks to mihomo's REST API on the loopback interface.
type controller struct {
	baseURL string
	secret  string
	client  *http.Client
}

func newController(port int, secret string) *controller {
	return &controller{
		// Hard-coded loopback: the control API must never be reachable off-box.
		baseURL: fmt.Sprintf("http://127.0.0.1:%d", port),
		secret:  secret,
		client:  &http.Client{Timeout: 5 * time.Second},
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
