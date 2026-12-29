// Package runner executes `opencode run` headlessly with hard timeouts,
// streamed logs, and artifact capture.
package runner

import (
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
	"github.com/Cairnstew-Projects/opencode-ci/internal/procgroup"
	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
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
	// UnsetEnv removes these environment variable names inherited from the
	// parent process. Callers use it to keep credentials already written to
	// auth.json out of the child's environment.
	UnsetEnv []string
	Stdout   io.Writer
	Stderr   io.Writer
	Log      *logx.Logger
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
	if err := safeio.WriteFileAtomic(arts.Prompt, []byte(opts.Prompt), 0o755, 0o600); err != nil {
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

	eventsFile, err := createArtifactFile(arts.Events)
	if err != nil {
		return nil, fmt.Errorf("runner: create events file: %w", err)
	}
	defer eventsFile.Close()
	stderrFile, err := createArtifactFile(arts.Stderr)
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
	cmd.Env = childEnv(opts.Env, opts.UnsetEnv)
	// Deliver the prompt on stdin instead of argv: a single argv entry is
	// capped by Linux MAX_ARG_STRLEN (128 KiB), which fails with "argument
	// list too long" for ordinary PR-sized diffs. `opencode run` reads stdin
	// as the message when no message argument is supplied.
	if opts.Prompt != "" {
		cmd.Stdin = strings.NewReader(opts.Prompt)
	}
	cmd.Stdout = io.MultiWriter(eventsFile, opts.Stdout)
	cmd.Stderr = io.MultiWriter(stderrFile, opts.Stderr)
	procgroup.Configure(cmd)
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
	if err != nil {
		if opts.Log != nil {
			opts.Log.Warn("could not parse event stream", "error", err.Error())
		}
		res.Errors = append(res.Errors, "events parse: "+err.Error())
	} else {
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
	if werr := safeio.WriteFileAtomic(res.ResponsePath, []byte(res.Response+"\n"), 0o755, 0o644); werr != nil {
		if opts.Log != nil {
			opts.Log.Warn("could not write response artifact", "error", werr.Error())
		}
		res.ResponsePath = ""
	}
	return res, nil
}

// createArtifactFile opens a streamed artifact for writing without following a
// pre-planted symlink or opening a device/FIFO in its place.
func createArtifactFile(path string) (*os.File, error) {
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(path); err != nil {
				return nil, err
			}
		} else if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return os.Create(path)
}

func childEnv(add, unset []string) []string {
	drop := make(map[string]struct{}, len(unset))
	for _, name := range unset {
		if name = strings.TrimSpace(name); name != "" {
			drop[name] = struct{}{}
		}
	}
	env := make([]string, 0, len(os.Environ())+len(add))
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if _, ok := drop[name]; ok {
			continue
		}
		env = append(env, kv)
	}
	return append(env, add...)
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
	return safeio.WriteFileAtomic(path, append(data, '\n'), 0o755, 0o644)
}

// ReadResult loads a result JSON artifact written by WriteResult.
func ReadResult(path string) (*Result, error) {
	data, err := safeio.ReadFile(path, safeio.MaxResultBytes)
	if err != nil {
		return nil, err
	}
	var res Result
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, err
	}
	return &res, nil
}
