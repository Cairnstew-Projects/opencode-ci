package smartci

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeScript(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func withFakePath(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestExecutePassAndFail(t *testing.T) {
	bin := t.TempDir()
	writeScript(t, bin, "nix", `echo "checking flake"; exit 0`)
	withFakePath(t, bin)

	root := t.TempDir()
	writeProjectFile(t, root, "flake.nix", "{ }\n")
	plan, err := PlanFor(root, Config{Timeout: "10s"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res := Execute(context.Background(), plan, RunOptions{Timeout: time.Second})
	if res.Passed != 1 || res.Failed != 0 || res.Status != StatusPassed || res.ExitCode() != 0 {
		t.Fatalf("expected pass: %+v", res)
	}
	if !strings.Contains(res.Probes[0].Output, "checking flake") {
		t.Errorf("output not captured: %+v", res.Probes[0])
	}

	writeScript(t, bin, "nix", `echo "flake broken"; exit 3`)
	plan, err = PlanFor(root, Config{Timeout: "10s"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res = Execute(context.Background(), plan, RunOptions{Timeout: time.Second})
	if res.Failed != 1 || res.Status != StatusFailed || res.ExitCode() != 1 {
		t.Fatalf("expected failure: %+v", res)
	}
	pr := res.Probes[0]
	if pr.ExitCode != 3 || pr.Reason != "exited 3" || !strings.Contains(pr.Output, "flake broken") {
		t.Errorf("unexpected result: %+v", pr)
	}
}

func TestExecuteRunsInProbeDir(t *testing.T) {
	bin := t.TempDir()
	writeScript(t, bin, "nix", `pwd; echo "VAR=$SMART_TEST_VAR"; exit 0`)
	withFakePath(t, bin)

	root := t.TempDir()
	writeProjectFile(t, root, "sub/flake.nix", "{ }\n")
	plan, err := PlanFor(root, Config{Timeout: "10s"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res := Execute(context.Background(), plan, RunOptions{Timeout: time.Second, Env: []string{"SMART_TEST_VAR=yes"}})
	if res.Failed != 0 {
		t.Fatalf("probe failed: %+v", res)
	}
	out := res.Probes[0].Output
	if !strings.Contains(out, filepath.Join(root, "sub")) {
		t.Errorf("probe did not run in sub/: %q", out)
	}
	if !strings.Contains(out, "VAR=yes") {
		t.Errorf("extra env not passed: %q", out)
	}
	if res.Probes[0].Dir != "sub" {
		t.Errorf("dir = %q", res.Probes[0].Dir)
	}
}

func TestExecuteSkipsMissingToolsUnlessStrict(t *testing.T) {
	plan := Plan{
		Probes: []PlannedProbe{{
			ID: "python-lint", Stack: StackPython, Title: "Python lint",
			Reason: "no supported linter installed (tried ruff, pylint, flake8)",
		}},
	}
	res := Execute(context.Background(), plan, RunOptions{})
	if res.Skipped != 1 || res.Failed != 0 || res.ExitCode() != 0 {
		t.Fatalf("default missing-tool behaviour: %+v", res)
	}
	if res.Probes[0].Status != StatusSkipped || res.Probes[0].Reason == "" {
		t.Errorf("skipped probe = %+v", res.Probes[0])
	}

	strict := Execute(context.Background(), plan, RunOptions{FailOnMissingTools: true})
	if strict.Failed != 1 || strict.ExitCode() != 1 {
		t.Fatalf("strict missing-tool behaviour: %+v", strict)
	}
	if strict.Probes[0].Status != StatusFailed || strict.Probes[0].Reason == "" {
		t.Errorf("strict failed probe = %+v", strict.Probes[0])
	}
}

func TestExecuteTimesOut(t *testing.T) {
	bin := t.TempDir()
	writeScript(t, bin, "nix", `sleep 5`)
	withFakePath(t, bin)
	root := t.TempDir()
	writeProjectFile(t, root, "flake.nix", "{ }\n")
	plan, err := PlanFor(root, Config{Timeout: "10s"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res := Execute(context.Background(), plan, RunOptions{Timeout: 50 * time.Millisecond})
	if res.Failed != 1 {
		t.Fatalf("expected timeout failure: %+v", res)
	}
	pr := res.Probes[0]
	if pr.ExitCode != 124 || !strings.Contains(pr.Reason, "timed out") {
		t.Errorf("timeout result = %+v", pr)
	}
	if pr.DurationMS > 3000 {
		t.Errorf("timeout did not kill process group promptly: %dms", pr.DurationMS)
	}
}

func TestExecuteTruncatesLargeOutput(t *testing.T) {
	bin := t.TempDir()
	writeScript(t, bin, "nix", `i=0; while [ $i -lt 200 ]; do echo "line $i"; i=$((i+1)); done`)
	withFakePath(t, bin)
	root := t.TempDir()
	writeProjectFile(t, root, "flake.nix", "{ }\n")
	plan, err := PlanFor(root, Config{Timeout: "10s"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res := Execute(context.Background(), plan, RunOptions{Timeout: 2 * time.Second, MaxOutputBytes: 160})
	pr := res.Probes[0]
	if !pr.Truncated {
		t.Fatalf("expected truncated output: %+v", pr)
	}
	if !strings.Contains(pr.Output, "(output truncated)") {
		t.Errorf("missing truncation marker: %q", pr.Output)
	}
	if len(pr.Output) > 260 {
		t.Errorf("output too large (%d bytes): %q", len(pr.Output), pr.Output)
	}
}

func TestTailWriterKeepsHeadAcrossWrites(t *testing.T) {
	w := &tailWriter{max: 40}
	if _, err := w.Write([]byte("HEAD-ERROR: compile failed\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("some middle output line\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("TAIL-SUMMARY\n")); err != nil {
		t.Fatal(err)
	}
	got := w.String()
	if !w.truncated || !strings.HasPrefix(got, "HEAD-ERROR") {
		t.Errorf("head was not preserved: %q", got)
	}
	if !strings.Contains(got, "(output truncated)") || !strings.HasSuffix(got, "TAIL-SUMMARY\n") {
		t.Errorf("truncated output = %q", got)
	}
}

func TestPunctuationAndReasonHelpers(t *testing.T) {
	if got := plural(1, ".py file"); got != "1 .py file" {
		t.Errorf("plural(1) = %q", got)
	}
	if got := plural(3, "shell script"); got != "3 shell scripts" {
		t.Errorf("plural(3) = %q", got)
	}
	if got := displayCommand(Command{Argv: []string{"ruff", "check", "."}, Dir: "sub"}); !strings.Contains(got, "sub") {
		t.Errorf("displayCommand = %q", got)
	}
}
