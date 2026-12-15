// Package network fans one scheduled agent run out across several repositories.
//
// The control repository holds the credential, the budget ledger, and the
// prompt templates; a target repository needs no workflow, secret, or variable
// of its own. Each target is cloned into a scratch directory, the agent runs
// there, the repository's own checks are executed, and the result is pushed as
// a branch plus a pull request.
package network

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/logx"
)

// Git wraps the git binary. It shells out rather than implementing the
// protocol, which keeps the module dependency-free.
type Git struct {
	Bin string
	Log *logx.Logger
	// Env replaces os.Environ() in tests; nil inherits the process environment.
	Env []string
}

func (g Git) bin() string {
	if strings.TrimSpace(g.Bin) != "" {
		return g.Bin
	}
	return "git"
}

func (g Git) env(token string) []string {
	base := g.Env
	if base == nil {
		base = os.Environ()
	}
	return append(append([]string{}, base...), authEnv(token)...)
}

// authEnv authenticates over HTTPS without putting the token in argv, where it
// would be visible in the process list and in any command echo.
func authEnv(token string) []string {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil
	}
	cred := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic " + cred,
		"GIT_TERMINAL_PROMPT=0",
	}
}

func (g Git) run(ctx context.Context, dir, token string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, g.bin(), args...)
	cmd.Dir = dir
	cmd.Env = g.env(token)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		// The token never reaches argv, but a failing git can echo the config
		// value, so the caller's secret list is the second line of defence.
		return text, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, trimForError(text))
	}
	return text, nil
}

func trimForError(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 400 {
		return s[:400] + "…"
	}
	return s
}

// Clone fetches a repository into dir. A shallow clone is enough for a
// template run; the branch is pushed back without needing history.
func (g Git) Clone(ctx context.Context, remote, dir, token string) error {
	if err := os.MkdirAll(parentDir(dir), 0o755); err != nil {
		return fmt.Errorf("create work dir: %w", err)
	}
	_, err := g.run(ctx, "", token, "clone", "--depth", "1", "--no-tags", remote, dir)
	return err
}

func parentDir(path string) string { return filepath.Dir(path) }

// CreateBranch checks out a new branch, discarding any existing local state.
func (g Git) CreateBranch(ctx context.Context, dir, branch, token string) error {
	_, err := g.run(ctx, dir, token, "checkout", "-B", branch)
	return err
}

// Status returns the porcelain status lines.
func (g Git) Status(ctx context.Context, dir, token string) (string, error) {
	return g.run(ctx, dir, token, "status", "--porcelain")
}

// HasChanges reports whether the working tree differs from HEAD.
func (g Git) HasChanges(ctx context.Context, dir, token string) (bool, error) {
	out, err := g.Status(ctx, dir, token)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

// ResetPaths restores the protected, run-owned paths from HEAD and deletes
// untracked files under them. The agent must never ship workflow, prompt, or
// config changes; a missing path is not an error.
func (g Git) ResetPaths(ctx context.Context, dir, token string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	args := append([]string{"checkout", "--"}, paths...)
	if _, err := g.run(ctx, dir, token, args...); err != nil {
		g.warn("could not restore protected paths", err)
	}
	clean := append([]string{"clean", "-fdq", "--"}, paths...)
	if _, err := g.run(ctx, dir, token, clean...); err != nil {
		g.warn("could not clean protected paths", err)
	}
	return nil
}

// DirtyPaths returns the porcelain status of the given paths. The runner uses
// it to prove the protected paths are clean before committing.
func (g Git) DirtyPaths(ctx context.Context, dir, token string, paths []string) (string, error) {
	args := append([]string{"status", "--porcelain", "--"}, paths...)
	return g.run(ctx, dir, token, args...)
}

func (g Git) warn(msg string, err error) {
	if g.Log != nil {
		g.Log.Warn(msg, "error", err.Error())
	}
}

// Commit stages everything and commits with the bot identity.
func (g Git) Commit(ctx context.Context, dir, token, subject, body string) error {
	if _, err := g.run(ctx, dir, token, "add", "-A"); err != nil {
		return err
	}
	args := []string{
		"-c", "user.name=" + BotName,
		"-c", "user.email=" + BotEmail,
		"commit", "-m", subject,
	}
	if strings.TrimSpace(body) != "" {
		args = append(args, "-m", body)
	}
	_, err := g.run(ctx, dir, token, args...)
	return err
}

// Push publishes the branch. The branch is run-owned and unique per run, so a
// retry may force it without risking someone else's work.
func (g Git) Push(ctx context.Context, dir, token, branch string) error {
	_, err := g.run(ctx, dir, token, "push", "--force", "origin", "HEAD:refs/heads/"+branch)
	return err
}

// DiffStat summarises what the agent changed, for the pull request body.
func (g Git) DiffStat(ctx context.Context, dir, token string) string {
	out, err := g.run(ctx, dir, token, "diff", "--stat", "HEAD")
	if err != nil {
		return ""
	}
	return out
}

const (
	// BotName and BotEmail identify the commit author.
	BotName  = "opencode-ci[bot]"
	BotEmail = "opencode-ci[bot]@users.noreply.github.com"
)

// ProtectedPaths are restored from HEAD before anything is committed: a
// template run may describe changes to them but may never ship them.
var ProtectedPaths = []string{".github", ".opencode-ci.json", "prompts", "opencode.json"}
