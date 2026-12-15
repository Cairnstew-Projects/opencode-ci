package network

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/logx"
)

// CheckResult is one executed verification command.
type CheckResult struct {
	Command string `json:"command"`
	Passed  bool   `json:"passed"`
	Output  string `json:"output,omitempty"`
}

// LookPath resolves a tool; replaceable in tests.
type LookPath func(string) (string, error)

// Detect returns the verification commands for the ecosystems present in dir.
//
// A detected command is only kept when its tool is installed, because a central
// runner cannot carry every toolchain. The caller treats an empty result as
// "unchecked", which is refused by default rather than pushed.
func Detect(dir string, look LookPath) []string {
	if look == nil {
		look = exec.LookPath
	}
	has := func(tool string) bool {
		_, err := look(tool)
		return err == nil
	}
	exists := func(name string) bool {
		st, err := os.Stat(filepath.Join(dir, name))
		return err == nil && !st.IsDir()
	}

	var checks []string
	switch {
	case exists("go.mod") && has("go"):
		checks = append(checks, "go build ./...", "go test ./...")
	case exists("pyproject.toml") && exists("uv.lock") && has("uv"):
		checks = append(checks, "uv run --locked python -m pytest -q")
	case exists("pyproject.toml") && has("python3"):
		checks = append(checks, "python3 -m pytest -q")
	}
	if exists("package.json") && has("npm") && hasTestScript(filepath.Join(dir, "package.json")) {
		checks = append(checks, "npm test --silent")
	}
	if exists("flake.nix") && has("nix") {
		checks = append(checks, "nix flake check --no-build")
	}
	return checks
}

func hasTestScript(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return false
	}
	return strings.TrimSpace(pkg.Scripts["test"]) != ""
}

// RunChecks executes each command in dir and stops at the first failure.
func RunChecks(ctx context.Context, dir string, checks []string, log *logx.Logger) []CheckResult {
	out := make([]CheckResult, 0, len(checks))
	for _, command := range checks {
		cmd := exec.CommandContext(ctx, "sh", "-c", command)
		cmd.Dir = dir
		raw, err := cmd.CombinedOutput()
		res := CheckResult{Command: command, Passed: err == nil, Output: trimOutput(string(raw))}
		out = append(out, res)
		if log != nil {
			log.Info("check finished", "command", command, "passed", res.Passed)
		}
		if err != nil {
			break
		}
	}
	return out
}

func trimOutput(s string) string {
	s = strings.TrimSpace(s)
	const max = 4000
	if len(s) > max {
		return "…" + s[len(s)-max:]
	}
	return s
}

// Failure returns the first failing check, or nil.
func Failure(results []CheckResult) *CheckResult {
	for i := range results {
		if !results[i].Passed {
			return &results[i]
		}
	}
	return nil
}

// FailedCommands renders the failing checks for an error message.
func FailedCommands(results []CheckResult) string {
	var failed []string
	for _, r := range results {
		if !r.Passed {
			failed = append(failed, r.Command)
		}
	}
	if len(failed) == 0 {
		return ""
	}
	return fmt.Sprintf("failed checks: %s", strings.Join(failed, ", "))
}
