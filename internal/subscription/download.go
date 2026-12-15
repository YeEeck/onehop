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

// downloadWording keeps each caller's established error text while the HTTP
// behavior stays shared. The zero value is not valid.
type downloadWording struct {
	invalidURL    error
	failurePrefix string
	readFailure   error
	limitLabel    string
}

var (
	errInvalidDownloadURL = errors.New("下载链接无效")
	errInvalidRedirect    = errors.New("重定向地址无效")
	errHTTPSDowngrade     = errors.New("拒绝从 HTTPS 重定向到 HTTP")
	errTooManyRedirects   = errors.New("重定向次数超过 10 次")
	errRedirectRejected   = errors.New("重定向被拒绝")

	fetchDownloadWording = downloadWording{
		invalidURL:    errInvalidDownloadURL,
		failurePrefix: "下载失败",
		readFailure:   errors.New("读取响应失败"),
		limitLabel:    "响应超过",
	}

	// Remote proxy-providers keep the warning and error wording they had before
	// the shared downloader was introduced.
	providerDownloadWording = downloadWording{
		invalidURL:    errors.New("provider URL 无效"),
		failurePrefix: "下载 provider 失败",
		readFailure:   errors.New("读取 provider 响应失败"),
		limitLabel:    "provider 超过",
	}
)

// Download fetches rawURL using onehop's single download policy: GET only, a
// fixed User-Agent, no application-level retries, standard TLS verification, a
// bounded timeout, a bounded response body and errors that never contain the
// URL. A redirect from HTTPS to HTTP is refused before the downgraded request
// is sent.
//
// onehop itself never resends a request. The default Go transport is kept so
// environment proxy settings keep working; that transport may transparently
// replay an idempotent GET when a reused keep-alive connection fails before a
// response arrives. Tests cover the application-level no-retry behavior.
func Download(rawURL string, opts DownloadOptions) ([]byte, error) {
	return download(rawURL, opts, fetchDownloadWording)
}

// download applies the shared HTTP policy and formats failures with the
// caller's wording.
func download(rawURL string, opts DownloadOptions, wording downloadWording) ([]byte, error) {
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxDownloadBytes
	}

	client := downloadClient(opts.HTTPClient)

	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil || !isHTTPDownloadURL(req.URL) {
		return nil, wording.invalidURL
	}
	// The User-Agent is fixed: no caller-provided headers are supported.
	req.Header.Set("User-Agent", downloadUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %s", wording.failurePrefix, scrubURLError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s: HTTP %d", wording.failurePrefix, resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, wording.readFailure
	}
	if int64(len(data)) > maxBytes {
		return nil, sizeLimitError(wording, maxBytes)
	}
	return data, nil
}

// downloadClient returns a copy of the caller's client whose redirect policy
// always enforces the shared hop limit and downgrade rule. The caller's own
// CheckRedirect, if any, still runs afterwards.
func downloadClient(injected *http.Client) *http.Client {
	client := &http.Client{Timeout: DefaultDownloadTimeout}
	// Keep the standard transport so environment proxy settings keep working.
	// It may transparently replay an idempotent GET on a failed reused
	// connection; onehop itself never retries and tests cover that rule.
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
		if !isHTTPDownloadURL(req.URL) {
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

// IsDownloadURL reports whether raw is an absolute http or https URL with a
// hostname. fetch's preflight validation and the downloader (initial URL and
// redirects) all use this rule so they cannot drift apart.
func IsDownloadURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && isHTTPDownloadURL(parsed)
}

func isHTTPDownloadURL(u *url.URL) bool {
	return u != nil && isHTTPOrHTTPS(u) && u.Hostname() != ""
}

func isHTTPOrHTTPS(u *url.URL) bool {
	return strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
}

func sizeLimitError(wording downloadWording, maxBytes int64) error {
	if maxBytes >= 1<<20 && maxBytes%(1<<20) == 0 {
		return fmt.Errorf("%s %d MiB 上限", wording.limitLabel, maxBytes>>20)
	}
	return fmt.Errorf("%s %d 字节上限", wording.limitLabel, maxBytes)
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
