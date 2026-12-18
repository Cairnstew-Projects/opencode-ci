package network

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/logx"
)

// Status values for a target.
const (
	StatusPushed    = "pushed"    // branch pushed and pull request open
	StatusUnchanged = "unchanged" // the agent produced no committable change
	StatusFailed    = "failed"    // an error, a failing check, or an unchecked tree
	StatusSkipped   = "skipped"   // the gate or the agent declined to run
)

// Job is one resolved target.
type Job struct {
	Repo         string
	Owner        string
	Name         string
	Template     string
	Checks       []string
	Branch       string
	WorkDir      string
	ArtifactsDir string
	ConfigPath   string
	RunID        string
}

// Outcome is what the agent produced for a job.
type Outcome struct {
	ExitCode     int
	TimedOut     bool
	Model        string
	MonthlyDelta float64
	RunDir       string
	ResponseFile string
}

// AgentFunc runs the agent for one job. The CLI implements it by invoking
// `opencode-ci run` in the checkout, so the gate, chain, auth, artifacts, and
// ledger paths stay single-sourced.
type AgentFunc func(ctx context.Context, job Job) (Outcome, error)

// API is the subset of the GitHub client the runner needs.
type API interface {
	GetRepo(ctx context.Context, repo string) (*github.RepoInfo, error)
	CreatePullRequest(ctx context.Context, repo string, req github.PullRequestRequest) (*github.PullRequest, error)
	FindOpenPullRequest(ctx context.Context, repo, owner, branch, base string) (*github.PullRequest, error)
}

// Result is the machine-readable outcome for one target.
type Result struct {
	Repo         string        `json:"repo"`
	Template     string        `json:"template,omitempty"`
	Branch       string        `json:"branch,omitempty"`
	Status       string        `json:"status"`
	Reason       string        `json:"reason,omitempty"`
	Model        string        `json:"model,omitempty"`
	MonthlyDelta float64       `json:"monthlyDelta,omitempty"`
	PullRequest  int           `json:"pullRequest,omitempty"`
	PullURL      string        `json:"pullUrl,omitempty"`
	Checks       []CheckResult `json:"checks,omitempty"`
	DiffStat     string        `json:"diffStat,omitempty"`
	RunDir       string        `json:"runDir,omitempty"`
	DurationMS   int64         `json:"durationMs"`
}

// Runner fans runs out across targets.
type Runner struct {
	Git            Git
	API            API
	Agent          AgentFunc
	Log            *logx.Logger
	Token          string
	AllowUnchecked bool
	// RemoteBase is the clone URL prefix; default https://github.com.
	RemoteBase string
}

// CheckMode describes how a job's verification set was chosen.
type CheckMode string

const (
	// CheckConfigured means the target config listed the commands.
	CheckConfigured CheckMode = "configured"
	// CheckDetected means the ecosystem was autodetected.
	CheckDetected CheckMode = "detected"
)

// ResolveChecks returns the commands to run and where they came from.
func ResolveChecks(job Job) ([]string, CheckMode) {
	if len(job.Checks) > 0 {
		return job.Checks, CheckConfigured
	}
	return Detect(job.WorkDir, nil), CheckDetected
}

// Execute runs one target end to end. It never merges: the pull request is the
// deliverable.
func (r *Runner) Execute(ctx context.Context, job Job) (res Result) {
	started := time.Now()
	res = Result{Repo: job.Repo, Template: job.Template, Branch: job.Branch}
	defer func() { res.DurationMS = time.Since(started).Milliseconds() }()

	fail := func(reason string) Result {
		res.Status = StatusFailed
		res.Reason = reason
		if r.Log != nil {
			r.Log.Error("target failed", "repo", job.Repo, "reason", reason)
		}
		return res
	}

	if err := guardWorkDir(job.WorkDir); err != nil {
		return fail(err.Error())
	}
	if err := os.RemoveAll(job.WorkDir); err != nil {
		return fail(fmt.Sprintf("reset work dir: %v", err))
	}

	remote := r.remoteBase() + "/" + job.Repo + ".git"
	if r.Log != nil {
		r.Log.Info("cloning target", "repo", job.Repo, "dir", job.WorkDir, "branch", job.Branch)
	}
	if err := r.Git.Clone(ctx, remote, job.WorkDir, r.Token); err != nil {
		return fail(err.Error())
	}
	if err := r.Git.CreateBranch(ctx, job.WorkDir, job.Branch, r.Token); err != nil {
		return fail(err.Error())
	}

	outcome, err := r.Agent(ctx, job)
	res.Model = outcome.Model
	res.MonthlyDelta = outcome.MonthlyDelta
	res.RunDir = outcome.RunDir
	if err != nil {
		return fail(err.Error())
	}
	if outcome.TimedOut {
		return fail("agent timed out")
	}
	switch outcome.ExitCode {
	case 0:
	case 20:
		res.Status = StatusSkipped
		res.Reason = "gate or model chain blocked the run"
		return res
	default:
		return fail(fmt.Sprintf("agent exited %d", outcome.ExitCode))
	}

	// The agent may describe changes to the run-owned paths; never ship them.
	if err := r.Git.ResetPaths(ctx, job.WorkDir, r.Token, ProtectedPaths); err != nil {
		return fail(err.Error())
	}
	// Proving the paths are clean is what makes "the agent may describe changes
	// to .github/ but never ship them" an invariant rather than a hope.
	if dirty, err := r.Git.DirtyPaths(ctx, job.WorkDir, r.Token, ProtectedPaths); err != nil {
		return fail(err.Error())
	} else if strings.TrimSpace(dirty) != "" {
		return fail("protected paths are still modified after restore: " + strings.TrimSpace(dirty))
	}
	changed, err := r.Git.HasChanges(ctx, job.WorkDir, r.Token)
	if err != nil {
		return fail(err.Error())
	}
	if !changed {
		res.Status = StatusUnchanged
		res.Reason = "agent produced no change"
		return res
	}

	checks, _ := ResolveChecks(job)
	if len(checks) == 0 {
		if !r.AllowUnchecked {
			return fail("no checks available for this repository; set network.allowUnchecked or list network.targets[].checks")
		}
		if r.Log != nil {
			r.Log.Warn("pushing without checks", "repo", job.Repo)
		}
	} else {
		res.Checks = RunChecks(ctx, job.WorkDir, checks, r.Log)
		if failed := Failure(res.Checks); failed != nil {
			return fail(FailedCommands(res.Checks))
		}
	}

	res.DiffStat = r.Git.DiffStat(ctx, job.WorkDir, r.Token)
	body := pullRequestBody(job, res)
	if err := r.Git.Commit(ctx, job.WorkDir, r.Token, commitSubject(job), body); err != nil {
		return fail(err.Error())
	}
	if err := r.Git.Push(ctx, job.WorkDir, r.Token, job.Branch); err != nil {
		return fail(err.Error())
	}

	pr, err := r.openPullRequest(ctx, job, body)
	if err != nil {
		// The branch is public and useful; report the PR failure without
		// pretending the work was lost.
		res.Status = StatusPushed
		res.Reason = "branch pushed but pull request failed: " + err.Error()
		return res
	}
	res.Status = StatusPushed
	res.PullRequest = pr.Number
	res.PullURL = pr.HTMLURL
	return res
}

func (r *Runner) openPullRequest(ctx context.Context, job Job, body string) (*github.PullRequest, error) {
	base := "main"
	info, err := r.API.GetRepo(ctx, job.Repo)
	if err != nil {
		return nil, fmt.Errorf("get repo default branch: %w", err)
	}
	if info != nil && strings.TrimSpace(info.DefaultBranch) != "" {
		base = info.DefaultBranch
	}
	existing, err := r.API.FindOpenPullRequest(ctx, job.Repo, job.Owner, job.Branch, base)
	if err != nil {
		// Guessing "no existing PR" here would create a duplicate on a
		// transient lookup failure; surface the error instead.
		return nil, fmt.Errorf("find open pull request: %w", err)
	}
	if existing != nil {
		return existing, nil
	}
	return r.API.CreatePullRequest(ctx, job.Repo, github.PullRequestRequest{
		Title: pullRequestTitle(job),
		Head:  job.Owner + ":" + job.Branch,
		Base:  base,
		Body:  body,
	})
}

func (r *Runner) remoteBase() string {
	if v := strings.TrimSpace(r.RemoteBase); v != "" {
		return strings.TrimRight(v, "/")
	}
	return "https://github.com"
}

// guardWorkDir refuses a path that is clearly not a scratch directory. The
// caller removes this path recursively, so paths that clean to a root or a
// parent traversal must be rejected before cleanup.
func guardWorkDir(dir string) error {
	raw := strings.TrimSpace(dir)
	if raw == "" {
		return fmt.Errorf("refusing to use %q as a work dir", dir)
	}
	clean := filepath.Clean(raw)
	if clean == "." || clean == ".." || clean == string(filepath.Separator) ||
		strings.HasPrefix(clean, ".."+string(filepath.Separator)) ||
		filepath.Dir(clean) == clean {
		return fmt.Errorf("refusing to use %q as a work dir", dir)
	}
	return nil
}

func commitSubject(job Job) string {
	return fmt.Sprintf("%s: automated change", job.Template)
}

func pullRequestTitle(job Job) string {
	return fmt.Sprintf("opencode: %s", job.Template)
}

func pullRequestBody(job Job, res Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Generated by [opencode-ci](https://github.com/Cairnstew-Projects/opencode-ci) from the central network runner.\n\n")
	fmt.Fprintf(&b, "- Target: `%s`\n- Template: `%s`\n", job.Repo, job.Template)
	if job.RunID != "" {
		fmt.Fprintf(&b, "- Run: `%s`\n", job.RunID)
	}
	if res.Model != "" {
		fmt.Fprintf(&b, "- Model: `%s`\n", res.Model)
	}
	fmt.Fprintf(&b, "- Monthly usage delta: `%.2fpp`\n", res.MonthlyDelta)
	if len(res.Checks) > 0 {
		b.WriteString("\n## Checks\n\n")
		for _, c := range res.Checks {
			mark := "x"
			if !c.Passed {
				mark = " "
			}
			fmt.Fprintf(&b, "- [%s] `%s`\n", mark, c.Command)
		}
	} else {
		b.WriteString("\n## Checks\n\nNo check could be detected for this repository (`network.allowUnchecked` is on).\n")
	}
	if stat := strings.TrimSpace(res.DiffStat); stat != "" {
		b.WriteString("\n## Diff\n\n```\n")
		b.WriteString(stat)
		b.WriteString("\n```\n")
	}
	b.WriteString("\nReview the diff before merging; nothing here merges automatically.\n")
	return b.String()
}
