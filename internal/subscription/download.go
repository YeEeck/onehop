package subscription

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultDownloadTimeout bounds one whole download, including redirects
	// and reading the response body.
	DefaultDownloadTimeout = 20 * time.Second
	// DefaultMaxDownloadBytes caps a subscription or provider response body.
	DefaultMaxDownloadBytes int64 = 32 << 20

	maxDownloadRedirects = 10
	downloadUserAgent    = "clash.meta"
)

// DownloadOptions configures a download. The zero value selects the shared
// defaults.
type DownloadOptions struct {
	// HTTPClient overrides the client used for the request. Its timeout and
	// transport are preserved (a zero timeout still gets the 20s default), and
	// its redirect policy, if any, is wrapped by the shared safety checks.
	HTTPClient *http.Client

	// MaxBytes caps the response body. Zero means DefaultMaxDownloadBytes.
	MaxBytes int64
}

var (
	errInvalidDownloadURL = errors.New("下载链接无效")
	errInvalidRedirect    = errors.New("重定向地址无效")
	errHTTPSDowngrade     = errors.New("拒绝从 HTTPS 重定向到 HTTP")
	errTooManyRedirects   = errors.New("重定向次数超过 10 次")
	errRedirectRejected   = errors.New("重定向被拒绝")
)

// Download fetches rawURL using onehop's single download policy: GET only, a
// fixed User-Agent, no retries, standard TLS verification, a bounded timeout,
// a bounded response body and errors that never contain the URL. A redirect
// from HTTPS to HTTP is refused before the downgraded request is sent.
func Download(rawURL string, opts DownloadOptions) ([]byte, error) {
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxDownloadBytes
	}

	client := downloadClient(opts.HTTPClient)

	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errInvalidDownloadURL
	}
	if !isHTTPScheme(req.URL) || req.URL.Host == "" {
		return nil, errInvalidDownloadURL
	}
	// The User-Agent is fixed: no caller-provided headers are supported.
	req.Header.Set("User-Agent", downloadUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载失败: %s", scrubURLError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("下载失败: HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, errors.New("读取响应失败")
	}
	if int64(len(data)) > maxBytes {
		return nil, sizeLimitError(maxBytes)
	}
	return data, nil
}

// downloadClient returns a copy of the caller's client whose redirect policy
// always enforces the shared hop limit and downgrade rule. The caller's own
// CheckRedirect, if any, still runs afterwards.
func downloadClient(injected *http.Client) *http.Client {
	client := &http.Client{Timeout: DefaultDownloadTimeout}
	base := http.RoundTripper(http.DefaultTransport)
	var previous func(req *http.Request, via []*http.Request) error

	if injected != nil {
		clone := *injected
		client = &clone
		previous = injected.CheckRedirect
		if client.Timeout <= 0 {
			client.Timeout = DefaultDownloadTimeout
		}
		if client.Transport != nil {
			base = client.Transport
		}
	}

	// Validate redirect Location headers before net/http can include their
	// value in a parse error; such errors would otherwise leak the target URL.
	client.Transport = downloadTransport{base: base}

	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > maxDownloadRedirects {
			return errTooManyRedirects
		}
		if len(via) > 0 {
			from := via[len(via)-1].URL
			if strings.EqualFold(from.Scheme, "https") && strings.EqualFold(req.URL.Scheme, "http") {
				return errHTTPSDowngrade
			}
		}
		if !isHTTPScheme(req.URL) || req.URL.Host == "" {
			return errInvalidRedirect
		}
		if previous != nil {
			if err := previous(req, via); err != nil {
				if errors.Is(err, http.ErrUseLastResponse) {
					return err
				}
				// A caller-supplied policy may embed URLs in its error; keep
				// the policy but not its text.
				return errRedirectRejected
			}
		}
		return nil
	}
	return client
}

// downloadTransport rejects redirect responses whose Location header cannot
// even be parsed, returning a URL-free error before net/http echoes the header.
type downloadTransport struct {
	base http.RoundTripper
}

func (t downloadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if isRedirectStatus(resp.StatusCode) {
		if location := resp.Header.Get("Location"); location != "" {
			if _, parseErr := req.URL.Parse(location); parseErr != nil {
				if resp.Body != nil {
					_ = resp.Body.Close()
				}
				return nil, errInvalidRedirect
			}
		}
	}
	return resp, nil
}

func isRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

func isHTTPScheme(u *url.URL) bool {
	return strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
}

func sizeLimitError(maxBytes int64) error {
	if maxBytes >= 1<<20 && maxBytes%(1<<20) == 0 {
		return fmt.Errorf("响应超过 %d MiB 上限", maxBytes>>20)
	}
	return fmt.Errorf("响应超过 %d 字节上限", maxBytes)
}

// scrubURLError strips every *url.Error wrapper, and with it the URL, from
// transport and redirect errors so tokens never reach output or logs.
func scrubURLError(err error) string {
	for err != nil {
		var urlErr *url.Error
		if !errors.As(err, &urlErr) {
			return err.Error()
		}
		err = urlErr.Err
	}
	return "网络错误"
}
