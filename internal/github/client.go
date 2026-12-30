package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/backoff"
)

// Client is a minimal GitHub REST client (stdlib only). It exists so the
// upstream issue pipeline never depends on a shelled-out `gh` for writes.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
	// Sleep is replaceable in tests. A nil Sleep waits with the request
	// context so cancellation stops a retry backoff promptly.
	Sleep func(time.Duration)
}

// APIError is a non-2xx response. It never carries the token.
type APIError struct {
	Status    int
	Method    string
	Path      string
	Message   string
	RateReset string
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("github: %s %s: HTTP %d", e.Method, e.Path, e.Status)
	if e.Message != "" {
		msg += ": " + e.Message
	}
	if e.RateReset != "" {
		msg += " (rate limit resets at " + e.RateReset + ")"
	}
	return msg
}

// IsStatus reports whether err is an APIError with the given status.
func IsStatus(err error, status int) bool {
	var api *APIError
	return errors.As(err, &api) && api.Status == status
}

// NewClient builds a client from the environment token.
func NewClient(token string) *Client {
	base := strings.TrimSpace(os.Getenv("OPENCODE_CI_GITHUB_API"))
	if base == "" {
		base = "https://api.github.com"
	}
	return NewClientURL(base, token)
}

// NewClientURL builds a client against an explicit base URL.
func NewClientURL(base, token string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(base, "/"),
		Token:   token,
		HTTP: &http.Client{
			Timeout: 20 * time.Second,
			// Transfers are detected from the 301 Location, so redirects must
			// not be followed silently.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (c *Client) send(ctx context.Context, method, path string, payload any, etag string) (*http.Response, error) {
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("github: encode request: %w", err)
		}
	}
	for attempt := 0; attempt < 3; attempt++ {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
		if err != nil {
			return nil, fmt.Errorf("github: build request: %w", err)
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		req.Header.Set("User-Agent", "opencode-ci")
		if c.Token != "" {
			req.Header.Set("Authorization", "Bearer "+c.Token)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}

		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, fmt.Errorf("github: %s %s: %w", method, path, err)
		}
		if !retryableResponse(method, resp) {
			return resp, nil
		}
		// Rate limit or transient server error: drain, back off, retry.
		wait := retryAfter(resp)
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if attempt == 2 {
			return nil, &APIError{Status: resp.StatusCode, Method: method, Path: path, Message: "retries exhausted", RateReset: resp.Header.Get("x-ratelimit-reset")}
		}
		if serr := c.sleep(ctx, wait); serr != nil {
			return nil, fmt.Errorf("github: %s %s: %w", method, path, serr)
		}
	}
	return nil, errors.New("github: unreachable")
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.Sleep(d)
		return ctx.Err()
	}
	return backoff.Sleep(ctx, d)
}

// retryableResponse reports whether a response is a transient failure or a
// GitHub (primary or secondary) rate limit. GitHub rate limits commonly arrive
// as 403 with x-ratelimit-remaining: 0 or a rate-limit body, not 429.
//
// Rate-limit responses are rejected before processing, so retrying them is safe
// for any method. A 5xx response may already have been processed, so only
// idempotent methods are retried; retrying a POST could create a duplicate
// issue, comment, or workflow dispatch.
func retryableResponse(method string, resp *http.Response) bool {
	if resp.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if resp.StatusCode >= 500 {
		return idempotentMethod(method)
	}
	if resp.StatusCode != http.StatusForbidden {
		return false
	}
	if resp.Header.Get("Retry-After") != "" || resp.Header.Get("x-ratelimit-remaining") == "0" {
		return true
	}
	peek, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(peek), resp.Body), resp.Body}
	low := strings.ToLower(string(peek))
	return strings.Contains(low, "rate limit")
}

func idempotentMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodDelete:
		return true
	default:
		return false
	}
}

func retryAfter(resp *http.Response) time.Duration {
	if v := strings.TrimSpace(resp.Header.Get("Retry-After")); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs >= 0 && secs <= 60 {
			return time.Duration(secs) * time.Second
		}
	}
	if v := strings.TrimSpace(resp.Header.Get("x-ratelimit-reset")); v != "" {
		if epoch, err := strconv.ParseInt(v, 10, 64); err == nil {
			if d := time.Until(time.Unix(epoch, 0)); d > 0 {
				if d > time.Minute {
					d = time.Minute
				}
				return d
			}
		}
	}
	return time.Second
}

func decode(resp *http.Response, out any) error {
	defer resp.Body.Close()
	return decodeBody(resp, out, 1<<20)
}

// decodeLimit is decode with an explicit response body cap. A workflow-run
// listing with 100 runs easily exceeds 1 MiB (each run carries URLs and
// metadata), so endpoints that list runs use a larger bound.
func decodeLimit(resp *http.Response, out any, maxBytes int64) error {
	defer resp.Body.Close()
	return decodeBody(resp, out, maxBytes)
}

func decodeBody(resp *http.Response, out any, maxBytes int64) error {
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return fmt.Errorf("github: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return &APIError{
			Status:    resp.StatusCode,
			Method:    resp.Request.Method,
			Path:      resp.Request.URL.Path,
			Message:   msg,
			RateReset: resp.Header.Get("x-ratelimit-reset"),
		}
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("github: decode response: %w", err)
		}
	}
	return nil
}

func repoPath(repo string) string {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return "/repos/" + url.PathEscape(repo)
	}
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}
