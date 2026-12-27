// Package usage reads the OpenCode Go subscription usage endpoint.
//
// Endpoint (undocumented, but stable in practice — the same one consumed by
// the nixos-config `opencode-go-usage` CLI):
//
//	GET https://opencode.ai/zen/go/v1/usage
//	Authorization: Bearer <api key>
//
// Response shape:
//
//	{"usage": {
//	  "rolling": {"percent": 12, "status": "ok",       "resetsAt": "..."},
//	  "weekly":  {"percent": 34, "status": "ok",       "resetsAt": "..."},
//	  "monthly": {"percent": 56, "status": "warning",  "resetsAt": "..."}
//	}}
//
// The API exposes percentages only — never dollar amounts — so every budget
// calculation in this module is percent-based by construction.
package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/backoff"
	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
)

// DefaultAPIURL is the OpenCode Go usage endpoint.
const DefaultAPIURL = "https://opencode.ai/zen/go/v1/usage"

// DefaultKeyEnvNames are the environment variables searched for an API key
// when no explicit key sources or custom keyEnv list are configured.
var DefaultKeyEnvNames = []string{"OPENCODE_API_KEY", "OPENCODE_GO_API_KEY", "OPENCODE_ZEN_API_KEY"}

// Window is one usage window (rolling 5h, weekly, or monthly).
type Window struct {
	Percent  float64   `json:"percent"`
	Status   string    `json:"status"`
	ResetsAt time.Time `json:"resetsAt"`
}

// Snapshot is the full usage response plus the client-side fetch timestamp.
type Snapshot struct {
	Usage     Usage     `json:"usage"`
	FetchedAt time.Time `json:"fetchedAt"`
}

// Usage holds the three windows.
type Usage struct {
	Rolling Window `json:"rolling"`
	Weekly  Window `json:"weekly"`
	Monthly Window `json:"monthly"`
}

// WindowNames is the canonical, ordered window list.
var WindowNames = []string{"rolling", "weekly", "monthly"}

// Get returns a window by name.
func (u Usage) Get(name string) Window {
	switch name {
	case "rolling":
		return u.Rolling
	case "weekly":
		return u.Weekly
	case "monthly":
		return u.Monthly
	default:
		return Window{}
	}
}

// Validate checks that every window carries a plausible percent.
func (s *Snapshot) Validate() error {
	if s == nil {
		return errors.New("usage: nil snapshot")
	}
	for _, name := range WindowNames {
		w := s.Usage.Get(name)
		if w.Percent < 0 || w.Percent > 100 {
			return fmt.Errorf("usage: %s.percent=%v out of range 0..100", name, w.Percent)
		}
	}
	return nil
}

// Client fetches usage snapshots.
type Client struct {
	APIURL    string
	Key       string
	HTTP      *http.Client
	UserAgent string
	// Sleep is replaceable in tests. A nil Sleep waits with the request
	// context so cancellation stops a retry backoff promptly.
	Sleep func(time.Duration)
}

// NewClient builds a Client. A zero timeout uses 20 seconds.
func NewClient(apiURL, key string, timeout time.Duration) *Client {
	if apiURL == "" {
		apiURL = DefaultAPIURL
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	return &Client{
		APIURL:    apiURL,
		Key:       key,
		HTTP:      &http.Client{Timeout: timeout},
		UserAgent: "opencode-ci",
	}
}

// HTTPError is returned for non-2xx responses.
type HTTPError struct {
	StatusCode int
	Body       string
}

func (e *HTTPError) Error() string {
	body := strings.TrimSpace(e.Body)
	if len(body) > 300 {
		body = body[:300] + "…"
	}
	return fmt.Sprintf("usage: HTTP %d: %s", e.StatusCode, body)
}

// Fetch retrieves and validates the current usage snapshot.
func (c *Client) Fetch(ctx context.Context) (*Snapshot, error) {
	if strings.TrimSpace(c.Key) == "" {
		return nil, errors.New("usage: empty API key")
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.APIURL, nil)
		if err != nil {
			return nil, fmt.Errorf("usage: build request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(c.Key))
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.UserAgent)

		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("usage: request: %w", err)
			if attempt < 2 {
				if serr := c.sleep(ctx, time.Second); serr != nil {
					return nil, fmt.Errorf("usage: request: %w", serr)
				}
				continue
			}
			return nil, lastErr
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if rerr != nil {
			lastErr = fmt.Errorf("usage: read response: %w", rerr)
			if attempt < 2 {
				if serr := c.sleep(ctx, time.Second); serr != nil {
					return nil, fmt.Errorf("usage: request: %w", serr)
				}
				continue
			}
			return nil, lastErr
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = &HTTPError{StatusCode: resp.StatusCode, Body: string(body)}
			if attempt < 2 {
				if serr := c.sleep(ctx, retryAfter(resp, body)); serr != nil {
					return nil, fmt.Errorf("usage: request: %w", serr)
				}
				continue
			}
			return nil, lastErr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, &HTTPError{StatusCode: resp.StatusCode, Body: string(body)}
		}

		var snap Snapshot
		if err := json.Unmarshal(body, &snap); err != nil {
			return nil, fmt.Errorf("usage: decode response: %w", err)
		}
		if err := snap.Validate(); err != nil {
			return nil, err
		}
		if snap.FetchedAt.IsZero() {
			snap.FetchedAt = time.Now().UTC()
		}
		return &snap, nil
	}
	return nil, lastErr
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

func retryAfter(resp *http.Response, body []byte) time.Duration {
	if v := strings.TrimSpace(resp.Header.Get("Retry-After")); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs >= 0 && secs <= 60 {
			return time.Duration(secs) * time.Second
		}
	}
	if strings.Contains(strings.ToLower(string(body)), "rate limit") || resp.StatusCode >= 500 {
		return time.Second
	}
	return time.Second
}

func Load(path string) (*Snapshot, error) {
	data, err := safeio.ReadFile(path, safeio.MaxStateBytes)
	if err != nil {
		return nil, fmt.Errorf("usage: read %s: %w", path, err)
	}
	return Parse(data)
}

// Parse decodes a snapshot from bytes.
func Parse(data []byte) (*Snapshot, error) {
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("usage: parse: %w", err)
	}
	if err := snap.Validate(); err != nil {
		return nil, err
	}
	return &snap, nil
}

// Write stores a snapshot atomically at path.
func Write(path string, s *Snapshot) error {
	if path == "" {
		return errors.New("usage: empty cache path")
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("usage: encode: %w", err)
	}
	if err := writePrivateAtomic(path, append(data, '\n'), 0o755); err != nil {
		return fmt.Errorf("usage: write cache: %w", err)
	}
	return nil
}

// writePrivateAtomic creates a unique 0600 temp file in the destination
// directory, then renames it over path. Using os.CreateTemp avoids following a
// pre-existing symlink at a predictable path+".tmp".
func writePrivateAtomic(path string, data []byte, dirMode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = tmp.Close()
		}
		_ = os.Remove(tmpName)
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	closed = true
	return os.Rename(tmpName, path)
}

// ResolveKey finds an API key using this precedence:
//
//  1. explicit
//  2. keyFile contents
//  3. the first non-empty env var in envNames (default OPENCODE_API_KEY,
//     OPENCODE_GO_API_KEY, OPENCODE_ZEN_API_KEY)
//  4. the local opencode auth.json (opencode-go, then opencode-zen, opencode)
//
// It returns the key and a human-readable source label (never the key).
func ResolveKey(explicit, keyFile string, envNames []string, authFile string) (string, string, error) {
	if strings.TrimSpace(explicit) != "" {
		return strings.TrimSpace(explicit), "flag", nil
	}
	if keyFile != "" {
		data, err := safeio.ReadFile(keyFile, safeio.MaxKeyBytes)
		if err != nil {
			return "", "", fmt.Errorf("usage: read key file: %w", err)
		}
		key := strings.TrimSpace(string(data))
		if key == "" {
			return "", "", fmt.Errorf("usage: key file %s is empty", keyFile)
		}
		return key, "key-file", nil
	}
	if len(envNames) == 0 {
		envNames = DefaultKeyEnvNames
	}
	for _, name := range envNames {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v, "env:" + name, nil
		}
	}
	if authFile == "" {
		authFile = DefaultAuthFile()
	}
	if key, provider, err := ReadAuthFile(authFile); err == nil && key != "" {
		return key, "auth.json:" + provider, nil
	}
	return "", "", errors.New("usage: no API key found (flag, key file, env, or opencode auth.json)")
}

// DefaultAuthFile returns the opencode auth.json path for the current user.
func DefaultAuthFile() string {
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "opencode", "auth.json")
}

// authEntry is one provider entry in opencode's auth.json.
type authEntry struct {
	Type string `json:"type"`
	Key  string `json:"key"`
}

// ReadAuthFile extracts a Go/Zen key from an opencode auth.json file. It tries
// opencode-go first, then opencode-zen, then opencode.
func ReadAuthFile(path string) (key, provider string, err error) {
	data, err := safeio.ReadFile(path, safeio.MaxStateBytes)
	if err != nil {
		return "", "", err
	}
	var entries map[string]authEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return "", "", fmt.Errorf("usage: parse auth.json: %w", err)
	}
	for _, name := range []string{"opencode-go", "opencode-zen", "opencode"} {
		if e, ok := entries[name]; ok && strings.TrimSpace(e.Key) != "" {
			return strings.TrimSpace(e.Key), name, nil
		}
	}
	return "", "", errors.New("usage: no opencode-go/opencode-zen key in auth.json")
}

// EnsureAuth merges one provider credential into opencode's auth.json,
// preserving every unrelated entry. It returns the file path written.
func EnsureAuth(dataDir, provider, key string) (string, error) {
	if provider == "" {
		provider = "opencode-go"
	}
	if strings.TrimSpace(key) == "" {
		return "", errors.New("usage: empty auth key")
	}
	if dataDir == "" {
		dataDir = filepath.Dir(DefaultAuthFile())
	}
	path := filepath.Join(dataDir, "auth.json")

	entries := map[string]authEntry{}
	data, rerr := safeio.ReadFile(path, safeio.MaxStateBytes)
	if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return "", fmt.Errorf("usage: read existing auth.json: %w", rerr)
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &entries); err != nil {
			return "", fmt.Errorf("usage: parse existing auth.json: %w", err)
		}
		if entries == nil {
			// A JSON null clears the map; recreate it before adding the entry.
			entries = map[string]authEntry{}
		}
	}
	entries[provider] = authEntry{Type: "api", Key: strings.TrimSpace(key)}

	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return "", fmt.Errorf("usage: encode auth.json: %w", err)
	}
	if err := writePrivateAtomic(path, append(data, '\n'), 0o700); err != nil {
		return "", fmt.Errorf("usage: write auth.json: %w", err)
	}
	return path, nil
}

// Providers returns the auth.json provider names present in a file, for
// diagnostics (no keys are returned).
func Providers(path string) ([]string, error) {
	data, err := safeio.ReadFile(path, safeio.MaxStateBytes)
	if err != nil {
		return nil, err
	}
	var entries map[string]authEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}
