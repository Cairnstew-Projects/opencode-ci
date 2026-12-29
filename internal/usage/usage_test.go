package usage

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
)

const fixture = `{
  "usage": {
    "rolling": {"percent": 12, "status": "ok", "resetsAt": "2026-12-10T23:00:00Z"},
    "weekly": {"percent": 34.5, "status": "ok", "resetsAt": "2026-12-14T00:00:00Z"},
    "monthly": {"percent": 56, "status": "warning", "resetsAt": "2026-12-20T09:25:34.123Z"}
  }
}`

func TestParse(t *testing.T) {
	s, err := Parse([]byte(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if s.Usage.Rolling.Percent != 12 || s.Usage.Weekly.Percent != 34.5 || s.Usage.Monthly.Percent != 56 {
		t.Fatalf("unexpected percentages: %+v", s.Usage)
	}
	if s.Usage.Monthly.ResetsAt.IsZero() {
		t.Fatal("resetsAt not parsed")
	}
}

func TestParseRejectsOutOfRange(t *testing.T) {
	bad := strings.Replace(fixture, `"monthly": {"percent": 56`, `"monthly": {"percent": 160`, 1)
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("expected out-of-range error")
	}
}

func TestClientFetch(t *testing.T) {
	var gotAuth, gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotUA = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fixture))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "secret-key", 5*time.Second)
	c.UserAgent = "opencode-ci/test"
	s, err := c.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer secret-key" {
		t.Fatalf("unexpected auth header %q", gotAuth)
	}
	if gotUA != "opencode-ci/test" {
		t.Fatalf("unexpected UA %q", gotUA)
	}
	if s.Usage.Monthly.Percent != 56 {
		t.Fatalf("unexpected monthly %v", s.Usage.Monthly.Percent)
	}
	if s.FetchedAt.IsZero() {
		t.Fatal("fetchedAt not set")
	}
}

// An out-of-range percentage from the live endpoint must be rejected just like
// one from a snapshot file; otherwise a malformed response could look like a
// valid allow decision.
func TestClientFetchRejectsOutOfRange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"usage":{
			"rolling":{"percent":1},
			"weekly":{"percent":2},
			"monthly":{"percent":160}
		}}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "k", time.Second)
	if _, err := c.Fetch(context.Background()); err == nil {
		t.Fatal("expected out-of-range response to be rejected")
	}
}

func TestClientHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusUnauthorized)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "k", time.Second)
	_, err := c.Fetch(context.Background())
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("want 401 error, got %v", err)
	}
}

func TestResolveKeyPrecedence(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "key")
	if err := os.WriteFile(keyFile, []byte("file-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	authFile := filepath.Join(dir, "auth.json")
	_ = os.WriteFile(authFile, []byte(`{"opencode-go":{"type":"api","key":"auth-key"}}`), 0o600)

	t.Setenv("OPENCODE_API_KEY", "env-key")

	key, source, err := ResolveKey("explicit", keyFile, nil, authFile)
	if err != nil || key != "explicit" || source != "flag" {
		t.Fatalf("explicit: %q %q %v", key, source, err)
	}
	key, source, err = ResolveKey("", keyFile, nil, authFile)
	if err != nil || key != "file-key" || source != "key-file" {
		t.Fatalf("file: %q %q %v", key, source, err)
	}
	key, source, err = ResolveKey("", "", []string{"OPENCODE_API_KEY"}, authFile)
	if err != nil || key != "env-key" || !strings.HasPrefix(source, "env:") {
		t.Fatalf("env: %q %q %v", key, source, err)
	}
	t.Setenv("OPENCODE_API_KEY", "")
	key, source, err = ResolveKey("", "", nil, authFile)
	if err != nil || key != "auth-key" || source != "auth.json:opencode-go" {
		t.Fatalf("auth: %q %q %v", key, source, err)
	}
}

func TestResolveKeyRejectsOversizedKeyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, []byte(strings.Repeat("k", safeio.MaxKeyBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ResolveKey("", path, nil, ""); err == nil {
		t.Fatal("expected oversized key file to be rejected")
	}
}

func TestEnsureAuthMerges(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(path, []byte(`{"anthropic":{"type":"api","key":"keep-me"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := EnsureAuth(dir, "opencode-go", "new-key")
	if err != nil {
		t.Fatal(err)
	}
	if got != path {
		t.Fatalf("unexpected path %q", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entries map[string]authEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	if entries["anthropic"].Key != "keep-me" {
		t.Fatalf("existing entry lost: %+v", entries)
	}
	if entries["opencode-go"].Key != "new-key" {
		t.Fatalf("new entry missing: %+v", entries)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("want 0600, got %o", st.Mode().Perm())
	}
}

func TestEnsureAuthDoesNotFollowPredictableTempSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("do not overwrite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, "auth.json.tmp")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := EnsureAuth(dir, "opencode-go", "new-key"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "do not overwrite" {
		t.Fatalf("predictable temp symlink was followed: %q", data)
	}
}

func TestEnsureAuthRejectsOversizedExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	body := strings.Repeat(" ", safeio.MaxStateBytes+1)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureAuth(dir, "opencode-go", "new-key"); !errors.Is(err, safeio.ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != body {
		t.Fatal("oversized existing auth.json was overwritten")
	}
}

func TestEnsureAuthHandlesNullExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(path, []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureAuth(dir, "opencode-go", "new-key"); err != nil {
		t.Fatalf("null auth.json should be replaced safely: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entries map[string]authEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	if entries["opencode-go"].Key != "new-key" {
		t.Fatalf("new entry missing: %+v", entries)
	}
}

func TestWriteAndLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage.json")
	s, err := Parse([]byte(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(path, s); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Usage.Weekly.Percent != 34.5 {
		t.Fatalf("round trip lost data: %+v", got.Usage)
	}
}

func TestFetchRetryWaitHonorsContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "key", 5*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	if _, err := c.Fetch(ctx); err == nil {
		t.Fatal("expected context cancellation error")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("retry wait ignored cancellation: %s", elapsed)
	}
}

func TestFetchRetriesTransientErrors(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("try later"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"usage": map[string]any{
			"rolling": map[string]any{"percent": 1}, "weekly": map[string]any{"percent": 2}, "monthly": map[string]any{"percent": 3},
		}})
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "key", time.Second)
	c.Sleep = func(time.Duration) {}
	snap, err := c.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || snap.Usage.Monthly.Percent != 3 {
		t.Fatalf("calls=%d snap=%+v", calls, snap)
	}
}

func TestResolveKeyReportsMalformedAuthFile(t *testing.T) {
	dir := t.TempDir()
	authFile := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(authFile, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENCODE_API_KEY", "")
	if _, _, err := ResolveKey("", "", []string{"OPENCODE_API_KEY"}, authFile); err == nil || !strings.Contains(err.Error(), "parse auth.json") {
		t.Fatalf("malformed auth.json should surface its parse error, got %v", err)
	}
}

func TestEnsureAuthRejectsUnknownAuthDir(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("HOME", "")
	if _, err := EnsureAuth("", "opencode-go", "new-key"); err == nil {
		t.Fatal("expected an error when the auth directory cannot be resolved")
	}
}
