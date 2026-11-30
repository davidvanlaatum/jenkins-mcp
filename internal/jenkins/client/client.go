package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/davidvanlaatum/dvgoutils/logging"

	"github.com/david/jenkins-mcp/internal/config"
	apperrors "github.com/david/jenkins-mcp/internal/errors"
)

type Client struct {
	mcpPluginMode string
	base          *url.URL
	username      string
	token         string
	http          *http.Client
	jar           *resettableCookieJar
	crumb         *Crumb
	crumbLock     sync.Mutex
}
type Crumb struct {
	RequestField string `json:"crumbRequestField"`
	Crumb        string `json:"crumb"`
}

func New(ctx context.Context, cfg config.ControllerConfig) (*Client, error) {
	parsed, err := url.Parse(strings.TrimRight(cfg.URL, "/"))
	if err != nil {
		return nil, err
	}
	logging.FromContext(ctx).DebugContext(ctx, "configured Jenkins controller", "controller", cfg.ID, "base_url", parsed.Redacted(), "base_path", parsed.EscapedPath())
	jar, err := newResettableCookieJar()
	if err != nil {
		return nil, err
	}
	return &Client{base: parsed, username: cfg.Username, token: cfg.Token, mcpPluginMode: cfg.MCPPluginMode, http: &http.Client{Timeout: 30 * time.Second, Jar: jar}, jar: jar}, nil
}
func (c *Client) BaseURL() string { return c.base.String() }

func (c *Client) GetJSON(ctx context.Context, path string, query url.Values, out any) error {
	status, body, headers, err := c.Do(ctx, http.MethodGet, path, query, nil, nil)
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return classify(status)
	}
	if version := headers.Get("X-Jenkins"); version != "" {
		if m, ok := out.(interface{ SetVersion(string) }); ok {
			m.SetVersion(version)
		}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return apperrors.Wrap(apperrors.CodeJenkins, "invalid Jenkins JSON response", err.Error())
	}
	return nil
}

func (c *Client) GetText(ctx context.Context, path string, query url.Values) (int, []byte, http.Header, error) {
	return c.Do(ctx, http.MethodGet, path, query, nil, nil)
}

func (c *Client) GetTextLimited(ctx context.Context, path string, query url.Values, maxBytes int64) (int, []byte, http.Header, bool, error) {
	return c.DoLimited(ctx, http.MethodGet, path, query, nil, nil, maxBytes)
}

func (c *Client) Post(ctx context.Context, path string, query url.Values, form url.Values) (int, []byte, http.Header, error) {
	encodedForm := ""
	if form != nil {
		encodedForm = form.Encode()
	}
	status, body, headers, err := c.postOnce(ctx, path, query, form != nil, encodedForm)
	if err != nil || status != http.StatusForbidden {
		return status, body, headers, err
	}
	c.clearCrumbSession(ctx)
	return c.postOnce(ctx, path, query, form != nil, encodedForm)
}

func (c *Client) postOnce(ctx context.Context, path string, query url.Values, hasForm bool, encodedForm string) (int, []byte, http.Header, error) {
	headers := http.Header{}
	if err := c.addCrumb(ctx, headers); err != nil {
		return 0, nil, nil, err
	}
	var body io.Reader
	if hasForm {
		body = strings.NewReader(encodedForm)
		headers.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return c.Do(ctx, http.MethodPost, path, query, body, headers)
}

func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body io.Reader, headers http.Header) (int, []byte, http.Header, error) {
	const maxBytes = 8 * 1024 * 1024
	status, b, responseHeaders, truncated, err := c.DoLimited(ctx, method, path, query, body, headers, maxBytes)
	if err == nil && truncated {
		err = apperrors.Wrap(apperrors.CodeJenkins, "Jenkins response exceeded maximum body size", map[string]any{"maxBytes": maxBytes})
	}
	return status, b, responseHeaders, err
}

func (c *Client) DoLimited(ctx context.Context, method, path string, query url.Values, body io.Reader, headers http.Header, maxBytes int64) (int, []byte, http.Header, bool, error) {
	u, err := c.endpointURL(path, query)
	if err != nil {
		return 0, nil, nil, false, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return 0, nil, nil, false, err
	}
	if c.username != "" || c.token != "" {
		req.SetBasicAuth(c.username, c.token)
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	started := time.Now()
	logging.FromContext(ctx).DebugContext(ctx, "sending Jenkins request", "method", method, "url", req.URL.Redacted(), "base_url", c.base.Redacted(), "request_path", path, "has_body", body != nil)
	res, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, nil, nil, false, err
		}
		logging.FromContext(ctx).WarnContext(ctx, "Jenkins request failed", "method", method, "url", req.URL.Redacted(), "duration_ms", time.Since(started).Milliseconds(), logging.Err(err))
		return 0, nil, nil, false, apperrors.Wrap(apperrors.CodeUnavailable, "Jenkins request failed", err.Error())
	}
	defer func() { _ = res.Body.Close() }()
	b, truncated, err := readLimited(res.Body, maxBytes)
	if err != nil {
		return 0, nil, nil, false, err
	}
	logging.FromContext(ctx).DebugContext(ctx, "completed Jenkins request", "method", method, "url", req.URL.Redacted(), "status", res.StatusCode, "duration_ms", time.Since(started).Milliseconds(), "bytes", len(b), "truncated", truncated, "jenkins_version", res.Header.Get("X-Jenkins"))
	return res.StatusCode, b, res.Header, truncated, nil
}

// GetToWriter streams an artifact without retaining its body in memory.
// The destination receives at most maxBytes; one extra byte detects overflow.
func (c *Client) GetToWriter(ctx context.Context, path string, dst io.Writer, maxBytes int64) (int64, error) {
	if maxBytes <= 0 {
		return 0, apperrors.Wrap(apperrors.CodeInvalidRequest, "artifact download limit must be positive", nil)
	}
	u, err := c.endpointURL(path, nil)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, err
	}
	if c.username != "" || c.token != "" {
		req.SetBasicAuth(c.username, c.token)
	}
	started := time.Now()
	logging.FromContext(ctx).DebugContext(ctx, "streaming Jenkins artifact", "url", req.URL.Redacted())
	res, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, err
		}
		return 0, apperrors.Wrap(apperrors.CodeUnavailable, "Jenkins request failed", err.Error())
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return 0, classify(res.StatusCode)
	}
	sizeError := func() error {
		return apperrors.Wrap(apperrors.CodeJenkins, "artifact exceeded maximum download size", map[string]any{"maxBytes": maxBytes})
	}
	if res.ContentLength > maxBytes {
		return 0, sizeError()
	}
	n, err := io.Copy(dst, io.LimitReader(res.Body, maxBytes))
	if err != nil {
		return n, err
	}
	// Probe separately to avoid maxBytes+1 overflow and writing past the limit.
	var extra [1]byte
	extraN, err := io.ReadFull(res.Body, extra[:])
	if extraN > 0 {
		return n, sizeError()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return n, err
	}
	logging.FromContext(ctx).DebugContext(ctx, "completed Jenkins artifact download", "url", req.URL.Redacted(), "bytes", n, "duration_ms", time.Since(started).Milliseconds())
	return n, nil
}

func (c *Client) endpointURL(path string, query url.Values) (*url.URL, error) {
	escapedPath := strings.TrimRight(c.base.EscapedPath(), "/") + "/" + strings.TrimLeft(path, "/")
	decodedPath, err := url.PathUnescape(escapedPath)
	if err != nil {
		return nil, apperrors.Wrap(apperrors.CodeInvalidRequest, "invalid Jenkins request path", map[string]any{"path": path})
	}

	u := *c.base
	u.Path = decodedPath
	u.RawPath = escapedPath
	u.RawQuery = query.Encode()
	return &u, nil
}

func (c *Client) addCrumb(ctx context.Context, headers http.Header) error {
	c.crumbLock.Lock()
	defer c.crumbLock.Unlock()

	if c.crumb == nil {
		var crumb Crumb
		status, body, _, err := c.Do(ctx, http.MethodGet, "crumbIssuer/api/json", nil, nil, nil)
		if err != nil {
			return err
		}
		if status == http.StatusNotFound || status == http.StatusForbidden {
			return nil
		}
		if status < 200 || status > 299 {
			return classify(status)
		}
		if err := json.NewDecoder(bytes.NewReader(body)).Decode(&crumb); err != nil {
			return err
		}
		c.crumb = &crumb
	}
	if c.crumb.RequestField != "" && c.crumb.Crumb != "" {
		headers.Set(c.crumb.RequestField, c.crumb.Crumb)
	}
	return nil
}

func (c *Client) clearCrumbSession(ctx context.Context) {
	c.crumbLock.Lock()
	defer c.crumbLock.Unlock()

	c.crumb = nil
	if err := c.jar.Reset(); err != nil {
		logging.FromContext(ctx).WarnContext(ctx, "failed to reset Jenkins cookie jar", logging.Err(err))
	}
}

type resettableCookieJar struct {
	mu  sync.Mutex
	jar *cookiejar.Jar
}

func newResettableCookieJar() (*resettableCookieJar, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &resettableCookieJar{jar: jar}, nil
}

func (j *resettableCookieJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()

	j.jar.SetCookies(u, cookies)
}

func (j *resettableCookieJar) Cookies(u *url.URL) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()

	return j.jar.Cookies(u)
}

func (j *resettableCookieJar) Reset() error {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()

	j.jar = jar
	return nil
}

func readBounded(reader io.Reader, maxBytes int64) ([]byte, error) {
	b, truncated, err := readLimited(reader, maxBytes)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, apperrors.Wrap(apperrors.CodeJenkins, "Jenkins response exceeded maximum body size", map[string]any{"maxBytes": maxBytes})
	}
	return b, nil
}

func readLimited(reader io.Reader, maxBytes int64) ([]byte, bool, error) {
	if maxBytes < 0 {
		maxBytes = 0
	}
	b, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(b)) > maxBytes {
		return b[:maxBytes], true, nil
	}
	return b, false, nil
}

func classify(status int) error {
	msg := fmt.Sprintf("Jenkins returned HTTP %d", status)
	detail := map[string]any{"status": status}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return apperrors.Wrap(apperrors.CodePermissionDenied, msg, detail)
	case http.StatusNotFound:
		return apperrors.Wrap(apperrors.CodeNotFound, msg, detail)
	default:
		return apperrors.Wrap(apperrors.CodeJenkins, msg, detail)
	}
}

// ResponseError maps a non-success Jenkins HTTP status to the structured error
// contract used by JSON and bounded text requests.
func ResponseError(status int) error {
	return classify(status)
}
