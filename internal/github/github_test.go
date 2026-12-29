package github

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "output")
	var stdout bytes.Buffer
	env := &Env{OutputPath: path, Enabled: true, Stdout: &stdout}

	if err := env.SetOutput("simple", "value"); err != nil {
		t.Fatal(err)
	}
	if err := env.SetOutput("multi", "line one\nline two"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := string(data)
	if !strings.Contains(out, "simple=value\n") {
		t.Fatalf("missing simple output:\n%s", out)
	}
	if !strings.Contains(out, "multi<<OPENCODE_CI_") || !strings.Contains(out, "line one\nline two\n") {
		t.Fatalf("missing heredoc output:\n%s", out)
	}
}

func TestSetOutputRejectsUnsafeKey(t *testing.T) {
	env := &Env{OutputPath: filepath.Join(t.TempDir(), "output")}
	for _, key := range []string{"", "bad=key", "bad\nkey", "bad\rkey", "bad<<key"} {
		if err := env.SetOutput(key, "value"); err == nil {
			t.Fatalf("SetOutput(%q) accepted an unsafe key", key)
		}
	}
}

func TestSetOutputsDeterministic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "output")
	env := &Env{OutputPath: path}
	if err := env.SetOutputs(map[string]string{"b": "2", "a": "1"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "a=1\nb=2\n" {
		t.Fatalf("unexpected order: %q", data)
	}
}

func TestAppendSummary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "summary.md")
	env := &Env{SummaryPath: path}
	if err := env.AppendSummary("## hi\n"); err != nil {
		t.Fatal(err)
	}
	if err := env.AppendSummary("## again\n"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "## hi\n## again\n" {
		t.Fatalf("unexpected summary: %q", data)
	}
}

func TestAnnotateAndMask(t *testing.T) {
	var out bytes.Buffer
	env := &Env{Enabled: true, Stdout: &out}
	env.Annotate("warning", "title, with: odd chars", "line\nbreak")
	env.Mask("super-secret")
	got := out.String()
	if !strings.Contains(got, "::warning title=title, with: odd chars::line%0Abreak\n") {
		t.Fatalf("unexpected annotation: %q", got)
	}
	if !strings.Contains(got, "::add-mask::super-secret\n") {
		t.Fatalf("missing mask: %q", got)
	}
}

func TestMaskEscapesLineBreaks(t *testing.T) {
	var out bytes.Buffer
	env := &Env{Enabled: true, Stdout: &out}
	env.Mask("line1\nline2%")
	if got := out.String(); got != "::add-mask::line1%0Aline2%25\n" {
		t.Fatalf("mask was not escaped: %q", got)
	}
}

func TestDisabledIsNoop(t *testing.T) {
	var out bytes.Buffer
	env := &Env{Enabled: false, Stdout: &out}
	if err := env.SetOutput("x", "y"); err != nil {
		t.Fatal(err)
	}
	env.Annotate("error", "t", "m")
	env.Mask("s")
	if out.Len() != 0 {
		t.Fatalf("expected no output, got %q", out.String())
	}
}

func TestSetOutputReturnsDelimiterEntropyError(t *testing.T) {
	old := randRead
	randRead = func([]byte) (int, error) { return 0, errors.New("no entropy") }
	defer func() { randRead = old }()

	path := filepath.Join(t.TempDir(), "output")
	env := &Env{OutputPath: path, Enabled: true}
	err := env.SetOutput("multi", "line one\nline two")
	if err == nil || !strings.Contains(err.Error(), "no entropy") {
		t.Fatalf("want delimiter error, got %v", err)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("output file should not be created when delimiter generation fails: %v", statErr)
	}
}
