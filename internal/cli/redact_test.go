package cli

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cairnstew-Projects/opencode-ci/internal/logx"
)

func TestRunRedactsOutputsAndStripsChildEnv(t *testing.T) {
	dir := t.TempDir()
	const secret = "super-secret-key-1234567890"
	t.Setenv("OPENCODE_API_KEY", secret)
	leakFile := filepath.Join(dir, "child-env.txt")
	t.Setenv("LEAK_FILE", leakFile)
	ghOutput := filepath.Join(dir, "github-output")
	ghSummary := filepath.Join(dir, "github-summary")
	t.Setenv("GITHUB_OUTPUT", ghOutput)
	t.Setenv("GITHUB_STEP_SUMMARY", ghSummary)

	usagePath := writeFile(t, dir, "usage.json", lowUsage)
	script := filepath.Join(dir, "fake-opencode")
	body := "#!/bin/sh\n" +
		`printf '%s' "${OPENCODE_API_KEY:-missing}" > "$LEAK_FILE"` + "\n" +
		"cat <<'EOF'\n" +
		`{"type":"session","sessionID":"` + secret + `"}` + "\n" +
		`{"type":"text","text":"hello"}` + "\n" +
		"EOF\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := writeFile(t, dir, "config.json", fmt.Sprintf(
		`{"run":{"decisionLog":%q,"sliceFile":%q}}`,
		filepath.Join(dir, "model.log"), filepath.Join(dir, "slices.json")))

	code, _, stderr := runCLI(t,
		"run",
		"--config", configPath,
		"--usage-file", usagePath,
		"--prompt", "x",
		"--opencode", script,
		"--auth-dir", filepath.Join(dir, "auth"),
		"--artifacts-dir", filepath.Join(dir, "artifacts"),
		"--no-gate", "--no-ledger", "--timeout", "5s",
	)
	if code != 0 {
		t.Fatalf("run failed: code=%d stderr=%s", code, stderr)
	}
	leak, err := os.ReadFile(leakFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(leak), secret) {
		t.Fatalf("child inherited credential env: %q", leak)
	}
	for name, path := range map[string]string{"GITHUB_OUTPUT": ghOutput, "GITHUB_STEP_SUMMARY": ghSummary} {
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			t.Fatalf("%s: %v", name, rerr)
		}
		if strings.Contains(string(data), secret) {
			t.Fatalf("%s leaked model-controlled secret: %s", name, data)
		}
		if !strings.Contains(string(data), "[REDACTED]") {
			t.Fatalf("%s did not record a redaction: %s", name, data)
		}
	}
}

func TestRunUnsetsCustomKeyEnv(t *testing.T) {
	dir := t.TempDir()
	const secret = "custom-env-key-1234567890"
	t.Setenv("CUSTOM_OPENCODE_KEY", secret)
	leakFile := filepath.Join(dir, "child-env.txt")
	t.Setenv("LEAK_FILE", leakFile)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(lowUsage))
	}))
	defer srv.Close()

	script := filepath.Join(dir, "fake-opencode")
	body := "#!/bin/sh\n" +
		`printf '%s' "${CUSTOM_OPENCODE_KEY:-missing}" > "$LEAK_FILE"` + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := writeFile(t, dir, "config.json", fmt.Sprintf(
		`{"run":{"decisionLog":%q,"sliceFile":%q}}`,
		filepath.Join(dir, "model.log"), filepath.Join(dir, "slices.json")))

	code, _, stderr := runCLI(t,
		"run",
		"--config", configPath,
		"--api-url", srv.URL,
		"--key-env", "CUSTOM_OPENCODE_KEY",
		"--prompt", "x",
		"--opencode", script,
		"--auth-dir", filepath.Join(dir, "auth"),
		"--artifacts-dir", filepath.Join(dir, "artifacts"),
		"--no-gate", "--no-ledger", "--no-github", "--timeout", "5s",
	)
	if code != 0 {
		t.Fatalf("run failed: code=%d stderr=%s", code, stderr)
	}
	leak, err := os.ReadFile(leakFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(leak) != "missing" {
		t.Fatalf("credential env reached child process: %q", leak)
	}
}

func TestRunResolvesCustomKeyEnvWithoutUsageLookup(t *testing.T) {
	dir := t.TempDir()
	const secret = "custom-env-key-explicit-model-123"
	t.Setenv("CUSTOM_OPENCODE_KEY", secret)
	leakFile := filepath.Join(dir, "child-env.txt")
	t.Setenv("LEAK_FILE", leakFile)

	script := filepath.Join(dir, "fake-opencode")
	body := "#!/bin/sh\n" +
		`printf '%s' "${CUSTOM_OPENCODE_KEY:-missing}" > "$LEAK_FILE"` + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := writeFile(t, dir, "config.json", fmt.Sprintf(
		`{"run":{"decisionLog":%q,"sliceFile":%q}}`,
		filepath.Join(dir, "model.log"), filepath.Join(dir, "slices.json")))

	code, _, stderr := runCLI(t,
		"run",
		"--config", configPath,
		"--model", "opencode-go/explicit-model",
		"--key-env", "CUSTOM_OPENCODE_KEY",
		"--prompt", "x",
		"--opencode", script,
		"--auth-dir", filepath.Join(dir, "auth"),
		"--artifacts-dir", filepath.Join(dir, "artifacts"),
		"--no-gate", "--no-ledger", "--no-github", "--timeout", "5s",
	)
	if code != 0 {
		t.Fatalf("run failed: code=%d stderr=%s", code, stderr)
	}
	leak, err := os.ReadFile(leakFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(leak) != "missing" {
		t.Fatalf("credential env reached child process: %q", leak)
	}
}

func TestRedactArtifacts(t *testing.T) {
	dir := t.TempDir()
	secret := "super-secret-key-123"
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("token="+secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("clean\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	redactArtifacts(dir, []string{secret}, nil)

	a, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
	if strings.Contains(string(a), secret) || !strings.Contains(string(a), "[REDACTED]") {
		t.Fatalf("secret not redacted: %s", a)
	}
	st, _ := os.Stat(filepath.Join(dir, "a.txt"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode changed to %o", st.Mode().Perm())
	}
	b, _ := os.ReadFile(filepath.Join(dir, "b.txt"))
	if string(b) != "clean\n" {
		t.Fatalf("clean file modified: %q", b)
	}
}

func TestRedactArtifactsWarnsOnScanFailure(t *testing.T) {
	var out bytes.Buffer
	log := logx.New(logx.Options{Out: &out, Level: logx.Warn})
	missing := filepath.Join(t.TempDir(), "missing")

	redactArtifacts(missing, []string{"super-secret-key-789"}, log)

	if !strings.Contains(out.String(), "could not scan artifacts for redaction") {
		t.Fatalf("walk error was silently ignored: %q", out.String())
	}
}

func TestRedactArtifactsSkipsSymlinks(t *testing.T) {
	dir := t.TempDir()
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "outside.txt")
	secret := "super-secret-key-456"
	if err := os.WriteFile(outside, []byte("token="+secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	redactArtifacts(dir, []string{secret}, nil)

	data, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), secret) {
		t.Fatalf("redaction followed a symlink outside the artifact directory: %q", data)
	}
}

func TestRedactArtifactsHandlesSecretAcrossChunkBoundary(t *testing.T) {
	dir := t.TempDir()
	secret := "super-secret-key-across-boundary"
	prefix := strings.Repeat("a", 32*1024-5)
	path := filepath.Join(dir, "events.ndjson")
	if err := os.WriteFile(path, []byte(prefix+secret+" tail"), 0o600); err != nil {
		t.Fatal(err)
	}

	redactArtifacts(dir, []string{secret}, nil)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), secret) {
		t.Fatal("secret spanning a read chunk boundary was not redacted")
	}
	if !strings.Contains(string(data), prefix+"[REDACTED] tail") {
		t.Fatalf("unexpected redacted content: %q", string(data)[len(prefix):])
	}
}
