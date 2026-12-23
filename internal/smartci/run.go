package smartci

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// RunOptions controls probe execution.
type RunOptions struct {
	// Timeout bounds one probe command. Zero uses DefaultTimeout.
	Timeout time.Duration
	// FailOnMissingTools counts a skipped probe (missing tool) as a failure.
	FailOnMissingTools bool
	// MaxOutputBytes bounds captured output per probe (head kept, tail kept).
	MaxOutputBytes int
	// Env appends environment entries to the inherited environment.
	Env []string
	// Log receives one human line per probe transition; nil is silent.
	Log func(format string, args ...any)
}

// DefaultMaxOutputBytes is the per-probe captured output cap.
const DefaultMaxOutputBytes = 16 * 1024

// Execute runs every planned probe in order. A failing probe does not stop the
// rest: the full report is more useful than the first error.
func Execute(ctx context.Context, plan Plan, opts RunOptions) Result {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxOut := opts.MaxOutputBytes
	if maxOut <= 0 {
		maxOut = DefaultMaxOutputBytes
	}
	res := Result{
		Root:   plan.Root,
		Stacks: plan.Stacks,
		Probes: make([]ProbeResult, 0, len(plan.Probes)),
	}
	started := time.Now()

	for _, p := range plan.Probes {
		pr := ProbeResult{
			ID:      p.ID,
			Stack:   p.Stack,
			Title:   p.Title,
			Command: append([]string(nil), p.Command.Argv...),
			Dir:     p.Command.Dir,
		}
		if !p.Runnable {
			pr.Status = StatusSkipped
			pr.Reason = p.Reason
			if opts.FailOnMissingTools {
				pr.Status = StatusFailed
				pr.ExitCode = 1
				pr.Reason = reasonOr(p.Reason, "required tool unavailable")
			}
			if opts.Log != nil {
				opts.Log("skip  %s: %s", p.ID, pr.Reason)
			}
			res.Probes = append(res.Probes, pr)
			accumulate(&res, pr)
			continue
		}

		// Tool selection already checked availability; re-check here so a
		// PATH change between plan and run is reported as a skip rather than
		// an obscure start error.
		if _, err := exec.LookPath(p.Command.Argv[0]); err != nil {
			pr.Status = StatusSkipped
			pr.Reason = fmt.Sprintf("tool not found: %s", p.Command.Argv[0])
			if opts.FailOnMissingTools {
				pr.Status = StatusFailed
				pr.ExitCode = 1
			}
			if opts.Log != nil {
				opts.Log("skip  %s: %s", p.ID, pr.Reason)
			}
			res.Probes = append(res.Probes, pr)
			accumulate(&res, pr)
			continue
		}

		if opts.Log != nil {
			opts.Log("run   %s: %s", p.ID, displayCommand(p.Command))
		}
		out := &tailWriter{max: maxOut}
		dir := plan.Root
		if p.Command.Dir != "" {
			dir = filepath.Join(plan.Root, filepath.FromSlash(p.Command.Dir))
		}
		runErr, exitCode, timedOut, dur := runCommand(ctx, p.Command.Argv, dir, timeout, out, opts.Env)
		pr.Output = strings.TrimSpace(out.String())
		pr.Truncated = out.truncated
		pr.DurationMS = dur.Milliseconds()
		switch {
		case timedOut:
			pr.Status = StatusFailed
			pr.ExitCode = 124
			pr.Reason = fmt.Sprintf("timed out after %s", timeout)
		case runErr != nil && exitCode < 0:
			pr.Status = StatusFailed
			pr.ExitCode = 1
			pr.Reason = runErr.Error()
		case exitCode != 0:
			pr.Status = StatusFailed
			pr.ExitCode = exitCode
			pr.Reason = fmt.Sprintf("exited %d", exitCode)
		default:
			pr.Status = StatusPassed
		}
		if opts.Log != nil {
			opts.Log("%s %s", statusVerb(pr.Status), p.ID)
		}
		res.Probes = append(res.Probes, pr)
		accumulate(&res, pr)
	}
	res.DurationMS = time.Since(started).Milliseconds()
	if res.Failed > 0 {
		res.Status = StatusFailed
	} else {
		res.Status = StatusPassed
	}
	return res
}

func accumulate(res *Result, pr ProbeResult) {
	switch pr.Status {
	case StatusPassed:
		res.Passed++
	case StatusFailed:
		res.Failed++
	default:
		res.Skipped++
	}
}

func statusVerb(status string) string {
	switch status {
	case StatusPassed:
		return "pass "
	case StatusFailed:
		return "FAIL "
	default:
		return "skip "
	}
}

func reasonOr(reason, fallback string) string {
	if strings.TrimSpace(reason) != "" {
		return reason
	}
	return fallback
}

func displayCommand(c Command) string {
	out := strings.Join(c.Argv, " ")
	if c.Dir != "" {
		return "in " + c.Dir + ": " + out
	}
	return out
}

// runCommand executes argv in dir with a per-probe timeout and returns the
// process error (nil for exit 0), exit code (-1 when it did not exit), timeout
// flag, and duration.
func runCommand(parent context.Context, argv []string, dir string, timeout time.Duration, out io.Writer, env []string) (error, int, bool, time.Duration) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.Dir = dir
	c.Env = append(os.Environ(), env...)
	c.Stdout = out
	c.Stderr = out
	configureProcessGroup(c)
	c.WaitDelay = 5 * time.Second

	err := c.Run()
	dur := time.Since(started)
	if ctx.Err() == context.DeadlineExceeded {
		return nil, 124, true, dur
	}
	if err == nil {
		return nil, 0, false, dur
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return err, exitErr.ExitCode(), false, dur
	}
	return err, -1, false, dur
}

// tailWriter keeps the first half and the most recent half of a large output
// stream, bounded by max, so both an early compile error and a late test
// summary survive truncation.
type tailWriter struct {
	mu        sync.Mutex
	max       int
	head      []byte
	tail      []byte
	truncated bool
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	if !w.truncated && len(w.head)+len(w.tail)+len(p) <= w.max {
		w.tail = append(w.tail, p...)
		return n, nil
	}
	w.truncated = true
	headCap := w.max / 2
	tailCap := w.max - headCap
	if len(w.head) < headCap {
		need := headCap - len(w.head)
		if len(w.tail) > 0 {
			take := len(w.tail)
			if take > need {
				take = need
			}
			w.head = append(w.head, w.tail[:take]...)
			w.tail = w.tail[take:]
			need -= take
		}
		if need > 0 && len(p) > 0 {
			take := len(p)
			if take > need {
				take = need
			}
			w.head = append(w.head, p[:take]...)
			p = p[take:]
		}
	}
	if len(p) > 0 {
		w.tail = append(w.tail, p...)
	}
	if len(w.tail) > tailCap {
		w.tail = w.tail[len(w.tail)-tailCap:]
	}
	return n, nil
}

func (w *tailWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.truncated {
		return string(w.tail)
	}
	switch {
	case len(w.head) == 0 && len(w.tail) == 0:
		return ""
	case len(w.head) == 0:
		return "... (output truncated) ...\n" + string(w.tail)
	case len(w.tail) == 0:
		return string(w.head) + "\n... (output truncated) ..."
	default:
		return string(w.head) + "\n... (output truncated) ...\n" + string(w.tail)
	}
}
