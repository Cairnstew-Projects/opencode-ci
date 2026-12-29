package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
)

func writeScript(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "opencode")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunCapturesAndParses(t *testing.T) {
	script := writeScript(t, `
printf '%s\n' "$@" > "$ARGS_FILE"
cat > "$STDIN_FILE"
cat <<'EOF'
{"type":"session","sessionID":"ses_123"}
{"type":"text","text":"hello"}
{"type":"error","message":"boom"}
{"type":"message","cost":0.0125,"tokens":{"input":10,"output":20}}
EOF
exit 3
`)
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	stdinFile := filepath.Join(dir, "stdin.txt")
	res, err := Run(context.Background(), Options{
		Binary:       script,
		Args:         []string{"--foo", "bar"},
		Prompt:       "do the thing",
		Model:        "opencode-go/test",
		Agent:        "build",
		Format:       "json",
		Archived:     true,
		Auto:         true,
		Timeout:      5 * time.Second,
		ArtifactsDir: dir,
		Env:          []string{"ARGS_FILE=" + argsFile, "STDIN_FILE=" + stdinFile},
		Stdout:       io.Discard,
		Stderr:       io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 {
		t.Fatalf("want exit 3, got %d", res.ExitCode)
	}
	if res.SessionID != "ses_123" {
		t.Fatalf("want session id, got %q", res.SessionID)
	}
	if res.Events != 4 {
		t.Fatalf("want 4 events, got %d", res.Events)
	}
	if res.Cost != 0.0125 {
		t.Fatalf("want cost 0.0125, got %v", res.Cost)
	}
	if res.Tokens["input"] != 10 || res.Tokens["output"] != 20 {
		t.Fatalf("unexpected tokens %+v", res.Tokens)
	}
	if len(res.Errors) != 1 || res.Errors[0] != "boom" {
		t.Fatalf("unexpected errors %+v", res.Errors)
	}
	if res.Response != "hello" {
		t.Fatalf("unexpected response %q", res.Response)
	}
	if res.ResponsePath == "" {
		t.Fatal("response artifact path missing")
	}
	if data, err := os.ReadFile(res.ResponsePath); err != nil || !strings.Contains(string(data), "hello") {
		t.Fatalf("response artifact missing content: %v %q", err, data)
	}

	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"run", "--format", "json", "--archived", "--auto", "--model", "opencode-go/test", "--agent", "build", "--foo", "bar"}
	got := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("arg order mismatch:\n got: %q\nwant: %q", got, want)
	}
	stdinData, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(stdinData) != "do the thing" {
		t.Fatalf("prompt not delivered on stdin: %q", stdinData)
	}

	if _, err := os.Stat(res.PromptPath); err != nil {
		t.Fatalf("prompt artifact missing: %v", err)
	}
	if _, err := os.Stat(res.EventsPath); err != nil {
		t.Fatalf("events artifact missing: %v", err)
	}
}

func TestRunDeliversLargePromptOnStdin(t *testing.T) {
	// Regression for "argument list too long": a 200 KiB prompt exceeds Linux
	// MAX_ARG_STRLEN (128 KiB) when passed as a single argv entry.
	const maxArgStrLen = 128 * 1024
	prompt := strings.Repeat("x", 200*1024)

	args := buildArgs(Options{Prompt: prompt})
	for _, arg := range args {
		if arg == prompt {
			t.Fatal("prompt must not be appended to argv")
		}
		if len(arg) > maxArgStrLen {
			t.Fatalf("argv entry of %d bytes exceeds MAX_ARG_STRLEN", len(arg))
		}
	}

	script := writeScript(t, "cat > \"$STDIN_FILE\"\n")
	dir := t.TempDir()
	stdinFile := filepath.Join(dir, "stdin.txt")
	res, err := Run(context.Background(), Options{
		Binary:       script,
		Prompt:       prompt,
		Timeout:      5 * time.Second,
		ArtifactsDir: dir,
		Env:          []string{"STDIN_FILE=" + stdinFile},
		Stdout:       io.Discard,
		Stderr:       io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("want exit 0, got %d", res.ExitCode)
	}
	for _, arg := range res.Command {
		if len(arg) > maxArgStrLen {
			t.Fatalf("recorded command contains a %d-byte argv entry", len(arg))
		}
	}
	data, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != prompt {
		t.Fatalf("child received %d bytes on stdin, want %d", len(data), len(prompt))
	}
}

func TestRunTimeoutKillsProcessGroup(t *testing.T) {
	script := writeScript(t, "sleep 30\n")
	dir := t.TempDir()
	start := time.Now()
	res, err := Run(context.Background(), Options{
		Binary:       script,
		Prompt:       "x",
		Timeout:      150 * time.Millisecond,
		ArtifactsDir: dir,
		Stdout:       io.Discard,
		Stderr:       io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || res.ExitCode != 124 {
		t.Fatalf("want timeout/124, got timedOut=%v exit=%d", res.TimedOut, res.ExitCode)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout did not kill promptly: %s", elapsed)
	}
}

func TestParseEventsIgnoresMalformedLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.ndjson")
	body := "not json\n{\"type\":\"text\"}\n{\"broken\"\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := ParseEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Events != 1 || s.Types["text"] != 1 {
		t.Fatalf("unexpected summary %+v", s)
	}
}

func TestParseEventsBoundsResponseAndErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.ndjson")
	chunk := strings.Repeat("x", 2<<20)
	var body strings.Builder
	for i := 0; i < 3; i++ {
		fmt.Fprintf(&body, "{\"type\":\"text\",\"text\":%q}\n", chunk)
	}
	for i := 0; i < MaxEventErrors+5; i++ {
		body.WriteString("{\"type\":\"error\",\"message\":\"boom\"}\n")
	}
	if err := os.WriteFile(path, []byte(body.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := ParseEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Text) > MaxEventResponseBytes+len(responseTruncatedLabel) {
		t.Fatalf("response not bounded: %d bytes", len(s.Text))
	}
	if !strings.HasSuffix(s.Text, responseTruncatedLabel) {
		t.Fatalf("response truncation not marked: %q", s.Text[len(s.Text)-40:])
	}
	if len(s.Errors) != MaxEventErrors+1 {
		t.Fatalf("errors not bounded: %d entries", len(s.Errors))
	}
	if last := s.Errors[len(s.Errors)-1]; !strings.Contains(last, "5 more error events omitted") {
		t.Fatalf("missing omitted-error marker: %q", last)
	}
}

func TestRunUnsetEnvKeepsCredentialOutOfChild(t *testing.T) {
	dir := t.TempDir()
	outFile := filepath.Join(dir, "env.txt")
	t.Setenv("OPENCODE_API_KEY", "super-secret-child-env")
	t.Setenv("OUT_FILE", outFile)

	script := writeScript(t, `printf '%s' "${OPENCODE_API_KEY:-missing}" > "$OUT_FILE"`)
	res, err := Run(context.Background(), Options{
		Binary:       script,
		Prompt:       "x",
		Timeout:      5 * time.Second,
		ArtifactsDir: dir,
		UnsetEnv:     []string{"OPENCODE_API_KEY"},
		Stdout:       io.Discard,
		Stderr:       io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("script exited %d", res.ExitCode)
	}
	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "missing" {
		t.Fatalf("credential env reached child process: %q", data)
	}
}

func TestRunReplacesPlantedSymlinksForEventStreams(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	events := filepath.Join(dir, "events.ndjson")
	stderr := filepath.Join(dir, "stderr.log")
	for _, path := range []string{events, stderr} {
		if err := os.Symlink(victim, path); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	script := writeScript(t, `printf '%s\n' '{"type":"text","text":"ok"}'`)
	res, err := Run(context.Background(), Options{
		Binary:       script,
		Prompt:       "x",
		Timeout:      5 * time.Second,
		ArtifactsDir: dir,
		Stdout:       io.Discard,
		Stderr:       io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("script exited %d", res.ExitCode)
	}
	victimData, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(victimData) != "keep" {
		t.Fatalf("stream write followed symlink: %q", victimData)
	}
	for _, path := range []string{events, stderr} {
		st, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			t.Fatalf("%s is not a regular artifact: %v", filepath.Base(path), st.Mode())
		}
	}
}

func TestRunReportsUnreadableEventStream(t *testing.T) {
	dir := t.TempDir()
	events := filepath.Join(dir, "events.ndjson")
	script := writeScript(t, `rm -f "$EVENTS"; mkdir "$EVENTS"`)
	res, err := Run(context.Background(), Options{
		Binary:       script,
		Prompt:       "x",
		Timeout:      5 * time.Second,
		ArtifactsDir: dir,
		Env:          []string{"EVENTS=" + events},
		Stdout:       io.Discard,
		Stderr:       io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(res.Errors, "\n"), "events parse:") {
		t.Fatalf("event stream parse failure was swallowed: %+v", res.Errors)
	}
}

func TestReadResultRejectsOversized(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.json")
	if err := os.WriteFile(path, []byte(strings.Repeat(" ", safeio.MaxResultBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadResult(path); err == nil {
		t.Fatal("expected oversized result artifact to be rejected")
	}
}

func TestWriteResult(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run.json")
	if err := WriteResult(path, &Result{ExitCode: 0, SessionID: "s"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"sessionId": "s"`) {
		t.Fatalf("unexpected result json: %s", data)
	}
}
