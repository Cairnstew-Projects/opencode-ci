// Package github writes the GitHub Actions integration surfaces:
// GITHUB_OUTPUT, GITHUB_STEP_SUMMARY, workflow annotations, and secret masks.
//
// Every helper is a no-op when the corresponding environment variable is
// absent, so the same CLI works locally without branching in callers.
package github

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
)

// Env captures the Actions files for one process.
type Env struct {
	OutputPath  string
	SummaryPath string
	Enabled     bool
	Stdout      io.Writer
}

// NewFromEnv builds an Env from the standard Actions variables.
func NewFromEnv(stdout io.Writer) *Env {
	if stdout == nil {
		stdout = os.Stdout
	}
	actions := strings.EqualFold(os.Getenv("GITHUB_ACTIONS"), "true")
	return &Env{
		OutputPath:  os.Getenv("GITHUB_OUTPUT"),
		SummaryPath: os.Getenv("GITHUB_STEP_SUMMARY"),
		Enabled:     actions || os.Getenv("GITHUB_OUTPUT") != "" || os.Getenv("GITHUB_STEP_SUMMARY") != "",
		Stdout:      stdout,
	}
}

// SetOutput appends one key/value pair to GITHUB_OUTPUT. Multi-line values use
// the heredoc form with a delimiter that cannot appear in the value.
func (e *Env) SetOutput(key, value string) error {
	if key == "" || strings.ContainsAny(key, "=\r\n") || strings.Contains(key, "<<") {
		return fmt.Errorf("github: invalid output key %q", key)
	}
	if e.OutputPath == "" {
		return nil
	}
	delim := ""
	if strings.ContainsAny(value, "\r\n") {
		var err error
		delim, err = outputDelimiter(value)
		if err != nil {
			return fmt.Errorf("github: generate output delimiter: %w", err)
		}
	}
	f, err := os.OpenFile(e.OutputPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("github: open GITHUB_OUTPUT: %w", err)
	}
	defer f.Close()

	if delim != "" {
		_, err = fmt.Fprintf(f, "%s<<%s\n%s\n%s\n", key, delim, value, delim)
	} else {
		_, err = fmt.Fprintf(f, "%s=%s\n", key, value)
	}
	if err != nil {
		return fmt.Errorf("github: write GITHUB_OUTPUT: %w", err)
	}
	return nil
}

var randRead = rand.Read

func outputDelimiter(value string) (string, error) {
	for {
		buf := make([]byte, 8)
		if _, err := randRead(buf); err != nil {
			return "", err
		}
		delim := "OPENCODE_CI_" + hex.EncodeToString(buf)
		if !strings.Contains(value, delim) {
			return delim, nil
		}
	}
}

// SetOutputs writes a map of outputs in sorted-key order for deterministic
// logs and tests.
func (e *Env) SetOutputs(values map[string]string) error {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	// Insertion sort: the map is tiny and this avoids importing sort solely
	// for determinism.
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	for _, k := range keys {
		if err := e.SetOutput(k, values[k]); err != nil {
			return err
		}
	}
	return nil
}

// AppendSummary appends Markdown to GITHUB_STEP_SUMMARY.
func (e *Env) AppendSummary(markdown string) error {
	if e.SummaryPath == "" || strings.TrimSpace(markdown) == "" {
		return nil
	}
	f, err := os.OpenFile(e.SummaryPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("github: open GITHUB_STEP_SUMMARY: %w", err)
	}
	defer f.Close()
	if _, err := io.WriteString(f, strings.TrimRight(markdown, "\n")+"\n"); err != nil {
		return fmt.Errorf("github: write summary: %w", err)
	}
	return nil
}

// Annotate emits a workflow annotation. It is harmless outside Actions only
// when the caller checks Enabled first; callers in this project do.
func (e *Env) Annotate(level, title, message string) {
	if !e.Enabled || e.Stdout == nil {
		return
	}
	switch level {
	case "error", "warning", "notice":
	default:
		level = "notice"
	}
	title = escape(title)
	message = escape(message)
	if title != "" {
		fmt.Fprintf(e.Stdout, "::%s title=%s::%s\n", level, title, message)
	} else {
		fmt.Fprintf(e.Stdout, "::%s::%s\n", level, message)
	}
}

// Mask asks the runner to redact a value from all subsequent log lines.
func (e *Env) Mask(value string) {
	if !e.Enabled || e.Stdout == nil || strings.TrimSpace(value) == "" {
		return
	}
	fmt.Fprintf(e.Stdout, "::add-mask::%s\n", escape(value))
}

func escape(s string) string {
	s = strings.ReplaceAll(s, "%", "%25")
	s = strings.ReplaceAll(s, "\r", "%0D")
	s = strings.ReplaceAll(s, "\n", "%0A")
	return s
}
