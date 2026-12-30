package network

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// API is the read-only GitHub surface the collector needs. *github.Client
// implements it; tests use a fake so collection and evaluation stay
// hermetic.
type API interface {
	GetWorkflow(ctx context.Context, repo, file string) (*github.WorkflowInfo, error)
	GetFile(ctx context.Context, repo, path, ref string) ([]byte, string, bool, error)
	ListRepoVariables(ctx context.Context, repo string) (map[string]string, error)
	ListOpenIssues(ctx context.Context, repo, label string, max int) ([]github.Issue, error)
	ListOpenPullRequests(ctx context.Context, repo string, max int) ([]github.PullRequest, error)
	ListCheckRuns(ctx context.Context, repo, ref string) ([]github.CheckRun, error)
	ListWorkflowRuns(ctx context.Context, repo string, since time.Time, status string, max int) ([]github.WorkflowRun, bool, error)
	GetEnvironment(ctx context.Context, repo, name string) (*github.Environment, error)
}

var _ API = (*github.Client)(nil)

// PRChecks is one open pull request with its head commit's check runs.
type PRChecks struct {
	Number         int
	Branch         string
	HeadSHA        string
	MergeableState string
	Runs           []github.CheckRun
	Err            string
}

// RepoData is the deterministic raw input collected for one repository. Every
// API failure is captured in the matching Err field so one unreadable
// repository never aborts the report.
type RepoData struct {
	Repo string

	Workflow    *github.WorkflowInfo
	WorkflowErr string

	Caller          []byte
	CallerFound     bool
	CallerErr       string
	ContextPaths    []string
	MissingContexts []string

	Scheduled      []byte
	ScheduledFound bool
	ScheduledErr   string

	VariablesState string // "ok", "unreadable", "error"
	Variables      map[string]string
	VariablesErr   string

	CiFailureIssues  []github.Issue
	CiFailureErr     string
	NeedsHumanIssues []github.Issue
	NeedsHumanErr    string

	OpenPRs     []github.PullRequest
	OpenPRsErr  string
	PRChecks    []PRChecks
	PRChecksErr string

	Runs          []github.WorkflowRun
	RunsTruncated bool
	RunsErr       string

	Environment        *github.Environment
	EnvironmentRead    bool
	EnvironmentErr     string
	EnvironmentMissing bool
}

// CollectOptions controls one collection pass.
type CollectOptions struct {
	Now            time.Time
	Since          time.Time
	CanaryMaxAge   time.Duration
	ExpectedMaxAge time.Duration
	MaxRuns        int
	MaxPRs         int
	MaxIssues      int
	ContextChecks  bool
}

func (o *CollectOptions) defaults() {
	if o.MaxRuns <= 0 {
		o.MaxRuns = 1000
	}
	if o.MaxPRs <= 0 {
		o.MaxPRs = 100
	}
	if o.MaxIssues <= 0 {
		o.MaxIssues = 100
	}
}

// runListSince widens the run listing to cover the canary and expected-workflow
// windows when either is older than the metric window, so one listing serves
// every checker.
func (o CollectOptions) runListSince() time.Time {
	since := o.Since
	for _, age := range []time.Duration{o.CanaryMaxAge, o.ExpectedMaxAge} {
		if age > 0 {
			if t := o.Now.Add(-age); t.Before(since) {
				since = t
			}
		}
	}
	return since
}

// Collector gathers RepoData for each repository, always in the given order.
type Collector struct {
	API  API
	Opts CollectOptions
}

// Collect reads every repository in repos order and returns one RepoData
// each. Only context cancellation stops the pass early.
func (c *Collector) Collect(ctx context.Context, repos []string) []RepoData {
	c.Opts.defaults()
	out := make([]RepoData, 0, len(repos))
	for _, repo := range repos {
		if ctx.Err() != nil {
			break
		}
		out = append(out, c.collectRepo(ctx, repo))
	}
	return out
}

func (c *Collector) collectRepo(ctx context.Context, repo string) RepoData {
	o := c.Opts
	d := RepoData{Repo: repo, VariablesState: "ok"}

	if wf, err := c.API.GetWorkflow(ctx, repo, "opencode-ci.yml"); err != nil {
		d.WorkflowErr = err.Error()
	} else {
		d.Workflow = wf
	}

	if data, _, found, err := c.API.GetFile(ctx, repo, ".github/workflows/opencode-ci.yml", ""); err != nil {
		d.CallerErr = err.Error()
	} else if found {
		d.Caller = data
		d.CallerFound = true
		d.ContextPaths = contextPaths(string(data))
		if o.ContextChecks {
			for _, path := range d.ContextPaths {
				if _, _, ok, cerr := c.API.GetFile(ctx, repo, path, ""); cerr != nil || !ok {
					d.MissingContexts = append(d.MissingContexts, path)
				}
			}
		}
	}

	if data, _, found, err := c.API.GetFile(ctx, repo, ".github/workflows/opencode-scheduled.yml", ""); err != nil {
		d.ScheduledErr = err.Error()
	} else if found {
		d.Scheduled = data
		d.ScheduledFound = true
	}

	if vars, err := c.API.ListRepoVariables(ctx, repo); err != nil {
		var apiErr *github.APIError
		if errors.As(err, &apiErr) && (apiErr.Status == 403 || apiErr.Status == 404 || apiErr.Status == 410) {
			d.VariablesState = "unreadable"
		} else {
			d.VariablesState = "error"
		}
		d.VariablesErr = err.Error()
	} else {
		d.Variables = vars
	}

	if issues, err := c.API.ListOpenIssues(ctx, repo, "ci-failure", o.MaxIssues); err != nil {
		d.CiFailureErr = err.Error()
	} else {
		d.CiFailureIssues = issues
	}
	if issues, err := c.API.ListOpenIssues(ctx, repo, "needs-human", o.MaxIssues); err != nil {
		d.NeedsHumanErr = err.Error()
	} else {
		d.NeedsHumanIssues = issues
	}

	if prs, err := c.API.ListOpenPullRequests(ctx, repo, o.MaxPRs); err != nil {
		d.OpenPRsErr = err.Error()
	} else {
		sort.Slice(prs, func(i, j int) bool { return prs[i].Number < prs[j].Number })
		d.OpenPRs = prs
		for _, pr := range prs {
			pc := PRChecks{
				Number:         pr.Number,
				Branch:         pr.Head.Ref,
				HeadSHA:        pr.Head.SHA,
				MergeableState: pr.MergeableState,
			}
			if strings.TrimSpace(pr.Head.SHA) == "" {
				pc.Err = "pull request has no head sha"
			} else if runs, cerr := c.API.ListCheckRuns(ctx, repo, pr.Head.SHA); cerr != nil {
				pc.Err = cerr.Error()
			} else {
				sort.Slice(runs, func(i, j int) bool { return runs[i].Name < runs[j].Name })
				pc.Runs = runs
			}
			d.PRChecks = append(d.PRChecks, pc)
		}
	}

	if runs, truncated, err := c.API.ListWorkflowRuns(ctx, repo, o.runListSince(), "", o.MaxRuns); err != nil {
		d.RunsErr = err.Error()
	} else {
		d.Runs = runs
		d.RunsTruncated = truncated
	}

	if env, err := c.API.GetEnvironment(ctx, repo, "production"); err != nil {
		d.EnvironmentErr = err.Error()
	} else if env == nil {
		d.EnvironmentMissing = true
	} else {
		d.Environment = env
		d.EnvironmentRead = true
	}
	return d
}

// contextPaths extracts the newline-separated paths under the first
// `context: |` block in a caller workflow, matching the rule in
// scripts/health-check.sh.
func contextPaths(workflow string) []string {
	lines := strings.Split(workflow, "\n")
	for i, line := range lines {
		trimmed := strings.TrimRight(line, "\r")
		indent, rest := splitIndent(trimmed)
		if !isContextBlockHeader(rest) {
			continue
		}
		var out []string
		for _, nxt := range lines[i+1:] {
			nxt = strings.TrimRight(nxt, "\r")
			if strings.TrimSpace(nxt) == "" {
				continue
			}
			nIndent, _ := splitIndent(nxt)
			if nIndent <= indent {
				break
			}
			out = append(out, strings.TrimSpace(nxt))
		}
		return out
	}
	return nil
}

func splitIndent(line string) (int, string) {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i, line[i:]
}

func isContextBlockHeader(rest string) bool {
	rest = strings.TrimSpace(rest)
	if !strings.HasPrefix(rest, "context:") {
		return false
	}
	value := strings.TrimSpace(strings.TrimPrefix(rest, "context:"))
	return value == "|" || value == "|-" || value == "|+"
}
