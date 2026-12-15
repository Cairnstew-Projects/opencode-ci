// Package runner executes `opencode run` headlessly with hard timeouts,
// streamed logs, and artifact capture.
package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/logx"
)

// Options controls one headless run.
type Options struct {
	Binary       string
	Args         []string // extra args after the standard flags
	Prompt       string
	Model        string
	Agent        string
	Format       string // json|default
	Archived     bool
	Auto         bool
	Dir          string
	Timeout      time.Duration
	ArtifactsDir string
	Env          []string
	Stdout       io.Writer
	Stderr       io.Writer
	Log          *logx.Logger
}

// Result is the outcome of a run.
type Result struct {
	ExitCode     int                `json:"exitCode"`
	TimedOut     bool               `json:"timedOut"`
	DurationMS   int64              `json:"durationMs"`
	SessionID    string             `json:"sessionId,omitempty"`
	Events       int                `json:"events"`
	EventTypes   map[string]int     `json:"eventTypes,omitempty"`
	Model        string             `json:"model,omitempty"`
	Cost         float64            `json:"cost,omitempty"`
	Tokens       map[string]float64 `json:"tokens,omitempty"`
	Errors       []string           `json:"errors,omitempty"`
	Response     string             `json:"-"`
	PromptPath   string             `json:"promptPath,omitempty"`
	EventsPath   string             `json:"eventsPath,omitempty"`
	StderrPath   string             `json:"stderrPath,omitempty"`
	ResponsePath string             `json:"responsePath,omitempty"`
	Command      []string           `json:"command"`
	StartedAt    time.Time          `json:"startedAt"`
	FinishedAt   time.Time          `json:"finishedAt"`
}

// Artifacts names the files a run writes.
type Artifacts struct {
	Dir        string
	Prompt     string
	Events     string
	Stderr     string
	ResultJSON string
}

// NewArtifacts returns the artifact layout under dir.
func NewArtifacts(dir string) Artifacts {
	return Artifacts{
		Dir:        dir,
		Prompt:     filepath.Join(dir, "prompt.md"),
		Events:     filepath.Join(dir, "events.ndjson"),
		Stderr:     filepath.Join(dir, "stderr.log"),
		ResultJSON: filepath.Join(dir, "run.json"),
	}
}

// Run executes opencode. A non-zero exit is returned in Result, not as an
// error; errors are reserved for failures to start or capture the process.
func Run(ctx context.Context, opts Options) (*Result, error) {
	if opts.Binary == "" {
		opts.Binary = "opencode"
	}
	if opts.Format == "" {
		opts.Format = "json"
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	arts := NewArtifacts(opts.ArtifactsDir)
	if err := os.MkdirAll(arts.Dir, 0o755); err != nil {
		return nil, fmt.Errorf("runner: create artifact dir: %w", err)
	}
	if err := os.WriteFile(arts.Prompt, []byte(opts.Prompt), 0o600); err != nil {
		return nil, fmt.Errorf("runner: write prompt artifact: %w", err)
	}

	args := buildArgs(opts)
	res := &Result{
		Command:    append([]string{opts.Binary}, args...),
		Model:      opts.Model,
		PromptPath: arts.Prompt,
		EventsPath: arts.Events,
		StderrPath: arts.Stderr,
		StartedAt:  time.Now().UTC(),
	}

	eventsFile, err := os.Create(arts.Events)
	if err != nil {
		return nil, fmt.Errorf("runner: create events file: %w", err)
	}
	defer eventsFile.Close()
	stderrFile, err := os.Create(arts.Stderr)
	if err != nil {
		return nil, fmt.Errorf("runner: create stderr file: %w", err)
	}
	defer stderrFile.Close()

	runCtx := ctx
	var cancel context.CancelFunc
	if opts.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}

	cmd := exec.CommandContext(runCtx, opts.Binary, args...)
	cmd.Dir = opts.Dir
	cmd.Env = append(os.Environ(), opts.Env...)
	// Deliver the prompt on stdin instead of argv: a single argv entry is
	// capped by Linux MAX_ARG_STRLEN (128 KiB), which fails with "argument
	// list too long" for ordinary PR-sized diffs. `opencode run` reads stdin
	// as the message when no message argument is supplied.
	if opts.Prompt != "" {
		cmd.Stdin = strings.NewReader(opts.Prompt)
	}
	cmd.Stdout = io.MultiWriter(eventsFile, opts.Stdout)
	cmd.Stderr = io.MultiWriter(stderrFile, opts.Stderr)
	configureProcessGroup(cmd)
	cmd.WaitDelay = 5 * time.Second

	if opts.Log != nil {
		opts.Log.Info("starting opencode", "binary", opts.Binary, "model", opts.Model, "agent", opts.Agent, "timeout", opts.Timeout.String())
	}

	startErr := cmd.Start()
	if startErr != nil {
		res.ExitCode = 127
		res.FinishedAt = time.Now().UTC()
		res.DurationMS = res.FinishedAt.Sub(res.StartedAt).Milliseconds()
		return res, fmt.Errorf("runner: start %s: %w", opts.Binary, startErr)
	}

	waitErr := cmd.Wait()
	res.FinishedAt = time.Now().UTC()
	res.DurationMS = res.FinishedAt.Sub(res.StartedAt).Milliseconds()

	if runCtx.Err() == context.DeadlineExceeded {
		res.TimedOut = true
		res.ExitCode = 124
		if opts.Log != nil {
			opts.Log.Warn("opencode timed out", "timeout", opts.Timeout.String())
		}
		return res, nil
	}

	if waitErr == nil {
		res.ExitCode = 0
	} else {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = 1
		}
	}

	summary, err := ParseEvents(arts.Events)
	if err == nil {
		res.SessionID = summary.SessionID
		res.Events = summary.Events
		res.EventTypes = summary.Types
		res.Cost = summary.Cost
		res.Tokens = summary.Tokens
		res.Errors = summary.Errors
		res.Response = summary.Text
	}

	// A stable response artifact makes the model output consumable by later
	// steps (e.g. posting a PR review) without parsing NDJSON in YAML.
	res.ResponsePath = filepath.Join(arts.Dir, "response.md")
	if werr := os.WriteFile(res.ResponsePath, []byte(res.Response+"\n"), 0o644); werr != nil {
		res.ResponsePath = ""
	}
	return res, nil
}

func buildArgs(opts Options) []string {
	args := []string{"run"}
	if opts.Format != "" {
		args = append(args, "--format", opts.Format)
	}
	if opts.Archived {
		args = append(args, "--archived")
	}
	if opts.Auto {
		args = append(args, "--auto")
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	if opts.Agent != "" {
		args = append(args, "--agent", opts.Agent)
	}
	args = append(args, opts.Args...)
	// The prompt is deliberately not an argument; Run pipes it on stdin.
	return args
}

// WriteResult stores the result JSON as an artifact.
func WriteResult(path string, res *Result) error {
	data, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// ReadResult loads a result JSON artifact written by WriteResult.
func ReadResult(path string) (*Result, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var res Result
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// EventSummary is the best-effort extraction from an NDJSON event stream.
type EventSummary struct {
	Events    int
	Types     map[string]int
	SessionID string
	Cost      float64
	Tokens    map[string]float64
	Errors    []string
	Text      string
}

// ParseEvents scans an NDJSON file produced by `opencode run --format json`.
// The event schema is not contractual, so every lookup is optional and the raw
// file is always preserved.
func ParseEvents(path string) (EventSummary, error) {
	s := EventSummary{Types: map[string]int{}, Tokens: map[string]float64{}}
	f, err := os.Open(path)
	if err != nil {
		return s, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			continue
		}
		s.Events++
		if typ, ok := obj["type"].(string); ok && typ != "" {
			s.Types[typ]++
			if strings.Contains(strings.ToLower(typ), "error") {
				if msg := stringField(obj, "message", "error"); msg != "" {
					s.Errors = append(s.Errors, msg)
				} else {
					s.Errors = append(s.Errors, typ)
				}
			}
		}
		if s.SessionID == "" {
			s.SessionID = stringField(obj, "sessionID", "sessionId", "session_id")
		}
		if role, _ := obj["role"].(string); !strings.EqualFold(role, "user") {
			if text := extractText(obj); text != "" {
				if s.Text != "" && !strings.HasSuffix(s.Text, "\n") {
					s.Text += "\n"
				}
				s.Text += text
			}
		}
		if v, ok := numberField(obj, "cost"); ok {
			s.Cost += v
		}
		if tokens, ok := obj["tokens"].(map[string]any); ok {
			for k, v := range tokens {
				if f, ok := toFloat(v); ok {
					s.Tokens[k] += f
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return s, err
	}
	return s, nil
}

// extractText pulls assistant-visible text out of the common event shapes. The
// schema is not contractual, so this is intentionally permissive; the raw
// NDJSON is always preserved for exact recovery.
func extractText(obj map[string]any) string {
	if v, ok := obj["text"].(string); ok && v != "" {
		return v
	}
	if part, ok := obj["part"].(map[string]any); ok {
		if v, ok := part["text"].(string); ok && v != "" {
			return v
		}
	}
	if v, ok := obj["content"].(string); ok && v != "" {
		return v
	}
	return ""
}

func stringField(obj map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := obj[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func numberField(obj map[string]any, key string) (float64, bool) {
	if v, ok := obj[key]; ok {
		return toFloat(v)
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}
