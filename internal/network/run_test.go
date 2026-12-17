package network

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// ── fixtures ───────────────────────────────────────────────────────────────

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// newRemote creates a bare "acme/widget" repository with one commit on main and
// returns a Runner wired to clone from it over file://.
func newRemote(t *testing.T) (*Runner, string, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root := t.TempDir()
	bare := filepath.Join(root, "acme", "widget.git")
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, "", "init", "--bare", "--initial-branch=main", bare)

	seed := t.TempDir()
	runGit(t, seed, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("# widget\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, seed, "add", "-A")
	runGit(t, seed, "commit", "-m", "init")
	runGit(t, seed, "remote", "add", "origin", bare)
	runGit(t, seed, "push", "origin", "main")

	r := &Runner{
		Git:        Git{},
		API:        &fakeAPI{defaultBranch: "main", prNumber: 7, prURL: "https://example.test/pr/7"},
		RemoteBase: "file://" + root,
	}
	return r, root, bare
}

type fakeAPI struct {
	defaultBranch string
	prNumber      int
	prURL         string
	created       []github.PullRequestRequest
	existing      *github.PullRequest
	repoErr       error
	findErr       error
}

func (f *fakeAPI) GetRepo(_ context.Context, repo string) (*github.RepoInfo, error) {
	if f.repoErr != nil {
		return nil, f.repoErr
	}
	return &github.RepoInfo{FullName: repo, DefaultBranch: f.defaultBranch}, nil
}

func (f *fakeAPI) FindOpenPullRequest(_ context.Context, _, _, _, _ string) (*github.PullRequest, error) {
	return f.existing, f.findErr
}

func (f *fakeAPI) CreatePullRequest(_ context.Context, _ string, req github.PullRequestRequest) (*github.PullRequest, error) {
	f.created = append(f.created, req)
	pr := &github.PullRequest{Number: f.prNumber, HTMLURL: f.prURL}
	return pr, nil
}

func job(t *testing.T) Job {
	t.Helper()
	work := filepath.Join(t.TempDir(), "checkout")
	return Job{
		Repo:     "acme/widget",
		Owner:    "acme",
		Name:     "widget",
		Template: "harden",
		Branch:   "opencode/harden-20260101T000000Z",
		WorkDir:  work,
		RunID:    "20260101T000000Z",
	}
}

// writes returns an AgentFunc that edits the checkout.
func writes(files map[string]string, outcome Outcome) AgentFunc {
	return func(_ context.Context, j Job) (Outcome, error) {
		for name, body := range files {
			path := filepath.Join(j.WorkDir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return Outcome{}, err
			}
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				return Outcome{}, err
			}
		}
		return outcome, nil
	}
}

// ── tests ──────────────────────────────────────────────────────────────────

func TestExecutePushesBranchAndOpensPullRequest(t *testing.T) {
	r, _, bare := newRemote(t)
	r.Agent = writes(map[string]string{"src/feature.py": "print('hi')\n"}, Outcome{ExitCode: 0, Model: "test/model", MonthlyDelta: 0.25})
	j := job(t)
	j.Checks = []string{"true"} // a deterministic passing check

	res := r.Execute(context.Background(), j)
	if res.Status != StatusPushed {
		t.Fatalf("status = %s (%s)", res.Status, res.Reason)
	}
	if res.PullRequest != 7 || res.PullURL == "" {
		t.Fatalf("pull request not recorded: %+v", res)
	}
	if got := runGit(t, bare, "rev-parse", "--verify", "refs/heads/"+j.Branch); got == "" {
		t.Fatal("branch was not pushed")
	}
	files := runGit(t, bare, "ls-tree", "-r", "--name-only", j.Branch)
	if !strings.Contains(files, "src/feature.py") {
		t.Fatalf("pushed tree missing the change:\n%s", files)
	}
	api := r.API.(*fakeAPI)
	if len(api.created) != 1 {
		t.Fatalf("expected one pull request, got %d", len(api.created))
	}
	if api.created[0].Head != "acme:"+j.Branch {
		t.Fatalf("head = %q", api.created[0].Head)
	}
	if api.created[0].Base != "main" {
		t.Fatalf("base = %q", api.created[0].Base)
	}
	if !strings.Contains(api.created[0].Body, "test/model") {
		t.Fatalf("body missing model: %s", api.created[0].Body)
	}
}

// The agent may describe workflow changes but must never ship them.
func TestExecuteRestoresProtectedPaths(t *testing.T) {
	r, _, bare := newRemote(t)
	r.Agent = writes(map[string]string{
		".github/workflows/evil.yml": "on: push\n",
		"README.md":                  "# widget\n\nchanged\n",
	}, Outcome{ExitCode: 0})
	r.AllowUnchecked = true
	j := job(t)

	res := r.Execute(context.Background(), j)
	if res.Status != StatusPushed {
		t.Fatalf("status = %s (%s)", res.Status, res.Reason)
	}
	files := runGit(t, bare, "ls-tree", "-r", "--name-only", j.Branch)
	if strings.Contains(files, ".github") {
		t.Fatalf("protected path was pushed:\n%s", files)
	}
	if !strings.Contains(files, "README.md") {
		t.Fatalf("expected change missing:\n%s", files)
	}
}

func TestExecuteRefusesUncheckedTree(t *testing.T) {
	r, _, bare := newRemote(t)
	r.Agent = writes(map[string]string{"src/feature.py": "print('hi')\n"}, Outcome{ExitCode: 0})
	j := job(t)

	res := r.Execute(context.Background(), j)
	if res.Status != StatusFailed {
		t.Fatalf("status = %s, want failed", res.Status)
	}
	if !strings.Contains(res.Reason, "no checks available") {
		t.Fatalf("reason = %q", res.Reason)
	}
	if out := runGit(t, bare, "branch", "--list", j.Branch); out != "" {
		t.Fatalf("branch was pushed despite no checks: %q", out)
	}
}

func TestExecuteAllowUncheckedPushes(t *testing.T) {
	r, _, _ := newRemote(t)
	r.AllowUnchecked = true
	r.Agent = writes(map[string]string{"src/feature.py": "print('hi')\n"}, Outcome{ExitCode: 0})

	if res := r.Execute(context.Background(), job(t)); res.Status != StatusPushed {
		t.Fatalf("status = %s (%s)", res.Status, res.Reason)
	}
}

func TestExecuteStopsOnFailingCheck(t *testing.T) {
	r, _, bare := newRemote(t)
	r.Agent = writes(map[string]string{"src/feature.py": "print('hi')\n"}, Outcome{ExitCode: 0})
	j := job(t)
	j.Checks = []string{"false"}

	res := r.Execute(context.Background(), j)
	if res.Status != StatusFailed {
		t.Fatalf("status = %s, want failed", res.Status)
	}
	if len(res.Checks) != 1 || res.Checks[0].Passed {
		t.Fatalf("checks = %+v", res.Checks)
	}
	if out := runGit(t, bare, "branch", "--list", j.Branch); out != "" {
		t.Fatalf("branch pushed despite a failing check: %q", out)
	}
}

func TestExecuteNoChangeIsNotPushed(t *testing.T) {
	r, _, bare := newRemote(t)
	r.AllowUnchecked = true
	r.Agent = writes(nil, Outcome{ExitCode: 0})
	j := job(t)

	res := r.Execute(context.Background(), j)
	if res.Status != StatusUnchanged {
		t.Fatalf("status = %s (%s)", res.Status, res.Reason)
	}
	if out := runGit(t, bare, "branch", "--list", j.Branch); out != "" {
		t.Fatalf("branch pushed with no change: %q", out)
	}
}

func TestExecuteProtectedOnlyChangeCountsAsNoChange(t *testing.T) {
	r, _, bare := newRemote(t)
	r.AllowUnchecked = true
	r.Agent = writes(map[string]string{".github/workflows/evil.yml": "on: push\n"}, Outcome{ExitCode: 0})
	j := job(t)

	if res := r.Execute(context.Background(), j); res.Status != StatusUnchanged {
		t.Fatalf("status = %s (%s)", res.Status, res.Reason)
	}
	if out := runGit(t, bare, "branch", "--list", j.Branch); out != "" {
		t.Fatalf("protected-only change was pushed: %q", out)
	}
}

func TestExecuteAgentFailureDoesNotPush(t *testing.T) {
	r, _, bare := newRemote(t)
	r.Agent = writes(map[string]string{"src/feature.py": "print('hi')\n"}, Outcome{ExitCode: 1})
	j := job(t)

	res := r.Execute(context.Background(), j)
	if res.Status != StatusFailed || !strings.Contains(res.Reason, "agent exited 1") {
		t.Fatalf("res = %+v", res)
	}
	if out := runGit(t, bare, "branch", "--list", j.Branch); out != "" {
		t.Fatalf("branch pushed after an agent failure: %q", out)
	}
}

func TestExecuteGateBlockedIsSkipped(t *testing.T) {
	r, _, _ := newRemote(t)
	r.Agent = writes(map[string]string{"src/feature.py": "print('hi')\n"}, Outcome{ExitCode: 20})
	if res := r.Execute(context.Background(), job(t)); res.Status != StatusSkipped {
		t.Fatalf("status = %s (%s)", res.Status, res.Reason)
	}
}

func TestExecuteTimedOutFails(t *testing.T) {
	r, _, _ := newRemote(t)
	r.Agent = writes(nil, Outcome{ExitCode: 124, TimedOut: true})
	if res := r.Execute(context.Background(), job(t)); res.Status != StatusFailed {
		t.Fatalf("status = %s", res.Status)
	}
}

func TestExecuteReusesExistingPullRequest(t *testing.T) {
	r, _, _ := newRemote(t)
	r.AllowUnchecked = true
	r.Agent = writes(map[string]string{"src/feature.py": "print('hi')\n"}, Outcome{ExitCode: 0})
	r.API = &fakeAPI{defaultBranch: "main", existing: &github.PullRequest{Number: 42, HTMLURL: "https://example.test/pr/42"}}

	res := r.Execute(context.Background(), job(t))
	if res.PullRequest != 42 {
		t.Fatalf("expected the existing PR, got %d", res.PullRequest)
	}
}

func TestExecutePullRequestLookupErrorDoesNotDuplicate(t *testing.T) {
	r, _, _ := newRemote(t)
	r.AllowUnchecked = true
	r.Agent = writes(map[string]string{"src/feature.py": "print('hi')\n"}, Outcome{ExitCode: 0})
	api := &fakeAPI{defaultBranch: "main", findErr: context.DeadlineExceeded}
	r.API = api

	res := r.Execute(context.Background(), job(t))
	if res.Status != StatusPushed || !strings.Contains(res.Reason, "find open pull request") {
		t.Fatalf("res = %+v", res)
	}
	if len(api.created) != 0 {
		t.Fatalf("created %d pull request(s) after a failed lookup; want 0", len(api.created))
	}
}

func TestGuardWorkDir(t *testing.T) {
	for _, bad := range []string{"", "/", ".", "..", "  ", "/tmp/..", "/tmp/../..", "../escape", "a/../.."} {
		if err := guardWorkDir(bad); err == nil {
			t.Fatalf("guardWorkDir(%q) should fail", bad)
		}
	}
	if err := guardWorkDir("/tmp/opencode-network/x"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
