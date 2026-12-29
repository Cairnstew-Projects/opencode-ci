package logx

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestRedaction(t *testing.T) {
	var out bytes.Buffer
	l := New(Options{Out: &out, Level: Info})
	l.AddSecret("super-secret-key")
	l.Info("using super-secret-key", "token", "super-secret-key", "note", "ok")
	got := out.String()
	if strings.Contains(got, "super-secret-key") {
		t.Fatalf("secret leaked: %s", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("expected redaction marker: %s", got)
	}
	if !strings.Contains(got, "note=ok") {
		t.Fatalf("non-secret field lost: %s", got)
	}
}

func TestSecretLikeKeysAreRedacted(t *testing.T) {
	var out bytes.Buffer
	l := New(Options{Out: &out, Level: Info})
	l.Info("value", "api_key", "anything")
	if strings.Contains(out.String(), "anything") {
		t.Fatalf("secret-ish key not redacted: %s", out.String())
	}
}

func TestJSONMode(t *testing.T) {
	var out bytes.Buffer
	l := New(Options{Out: &out, Level: Info, JSON: true})
	l.Info("hello", "k", "v")
	if !strings.Contains(out.String(), `"msg":"hello"`) || !strings.Contains(out.String(), `"k":"v"`) {
		t.Fatalf("unexpected json log: %s", out.String())
	}
}

func TestLevelFilter(t *testing.T) {
	var out bytes.Buffer
	l := New(Options{Out: &out, Level: Warn})
	l.Debug("hidden")
	l.Info("hidden too")
	l.Warn("visible")
	if strings.Contains(out.String(), "hidden") || !strings.Contains(out.String(), "visible") {
		t.Fatalf("level filter failed: %s", out.String())
	}
}

func TestRedactTextLongestFirstWithoutDuplicates(t *testing.T) {
	got := RedactText("value=abcdef and abcd", []string{"abcd", "abcdef", "abcdef"})
	if got != "value=[REDACTED] and [REDACTED]" {
		t.Fatalf("redactText = %q", got)
	}
	if clean := CleanSecrets([]string{"abcd", "abcdef", "abcdef"}); len(clean) != 2 || clean[0] != "abcdef" || clean[1] != "abcd" {
		t.Fatalf("CleanSecrets = %v", clean)
	}
}

func TestErrorFieldIsRedacted(t *testing.T) {
	var out bytes.Buffer
	l := New(Options{Out: &out, Level: Info})
	l.AddSecret("super-secret-key")
	l.Warn("request failed", "error", errors.New("upstream rejected super-secret-key"))
	if strings.Contains(out.String(), "super-secret-key") {
		t.Fatalf("secret leaked through error field: %s", out.String())
	}
	if !strings.Contains(out.String(), "[REDACTED]") {
		t.Fatalf("error field was not marked redacted: %s", out.String())
	}
}

func TestTextModeEscapesLineBreaks(t *testing.T) {
	var out bytes.Buffer
	l := New(Options{Out: &out, Level: Info})
	l.Info("line1\nline2", "detail", "a\r\nb")
	got := out.String()
	if strings.Count(got, "\n") != 1 {
		t.Fatalf("text log forged extra lines: %q", got)
	}
	if !strings.Contains(got, `line1\nline2`) || !strings.Contains(got, `detail=a\r\nb`) {
		t.Fatalf("line breaks were not escaped: %q", got)
	}
}
