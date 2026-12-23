// Package smartci implements a deterministic, model-free test suite that
// auto-selects modular probes from the infrastructure detected in a project.
//
// Detection reads lightweight facts (manifest files and extension counts) and
// each probe declares a single check for one stack: Python lint/tests, Nix
// flake checks, Go vet/tests, Node scripts, and so on. Selection is pure and
// deterministic; a missing tool produces a skipped probe with a reason instead
// of failing, unless the caller opts into strict tool handling.
package smartci

import (
	"fmt"
	"strings"
)

// Stack IDs are stable names shared by probes, config overrides and the
// workflow's `has_<stack>` outputs.
const (
	StackPython        = "python"
	StackNix           = "nix"
	StackGo            = "go"
	StackNode          = "node"
	StackRust          = "rust"
	StackShell         = "shell"
	StackTerraform     = "terraform"
	StackDocker        = "docker"
	StackGitHubActions = "github-actions"
)

// Stack is one detected infrastructure family and the files that evidenced it.
type Stack struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Evidence []string `json:"evidence"`
}

// Command is one resolved command to run. Dir is relative to the project root
// (empty means the root).
type Command struct {
	Argv []string `json:"argv"`
	Dir  string   `json:"dir,omitempty"`
	Tool string   `json:"tool,omitempty"`
}

// Selection is what a probe decides for one project.
type Selection struct {
	// Applies reports whether the project matches the probe's infrastructure.
	Applies bool
	// Command is the resolved command. Empty when Applies is true but the
	// required tool is unavailable; Reason then explains why.
	Command Command
	// Reason documents why the probe was selected or skipped.
	Reason string
}

// ToolLookup reports whether an executable is available. It is an interface so
// tests can inject a deterministic tool set without a PATH.
type ToolLookup interface {
	Has(name string) bool
}

// Probe is one modular check. Select must be pure: it consults detection facts
// and tool availability only, never the filesystem or the environment.
type Probe struct {
	ID          string                                     `json:"id"`
	Stack       string                                     `json:"stack"`
	Title       string                                     `json:"title"`
	Description string                                     `json:"description,omitempty"`
	Select      func(f *Facts, tools ToolLookup) Selection `json:"-"`
}

// Config is the optional `.opencode-ci.json` `smartci` block. Zero values mean
// auto-detection with no overrides.
type Config struct {
	// Disable removes stacks or probe IDs from selection.
	Disable []string `json:"disable,omitempty"`
	// Only restricts selection to the listed stacks or probe IDs.
	Only []string `json:"only,omitempty"`
	// Timeout is the per-probe command timeout (Go duration). Empty uses 10m.
	Timeout string `json:"timeout,omitempty"`
	// FailOnMissingTools turns a skipped probe whose tool is unavailable into
	// a failure instead of a skip.
	FailOnMissingTools bool `json:"failOnMissingTools,omitempty"`
}

// DefaultConfig returns the defaults used when the config block is absent.
func DefaultConfig() Config {
	return Config{Timeout: "10m"}
}

// Validate checks overrides against the registered probes and stacks.
func (c Config) Validate() error {
	known := KnownIDs()
	for _, name := range append(append([]string{}, c.Disable...), c.Only...) {
		if _, ok := known[name]; !ok {
			return fmt.Errorf("smartci: unknown stack or probe %q", name)
		}
	}
	if strings.TrimSpace(c.Timeout) != "" {
		if _, err := parseTimeout(c.Timeout); err != nil {
			return fmt.Errorf("smartci.timeout: %w", err)
		}
	}
	return nil
}

// PlannedProbe is one probe after detection and selection.
type PlannedProbe struct {
	ID       string  `json:"id"`
	Stack    string  `json:"stack"`
	Title    string  `json:"title"`
	Command  Command `json:"command,omitempty"`
	Reason   string  `json:"reason,omitempty"`
	Runnable bool    `json:"runnable"`
}

// Plan is the deterministic selection result.
type Plan struct {
	Root     string         `json:"root"`
	Stacks   []Stack        `json:"stacks"`
	Probes   []PlannedProbe `json:"probes"`
	Selected int            `json:"selected"`
}

// ProbeResult is the outcome of executing one planned probe.
type ProbeResult struct {
	ID         string   `json:"id"`
	Stack      string   `json:"stack"`
	Title      string   `json:"title"`
	Status     string   `json:"status"` // passed|failed|skipped
	Command    []string `json:"command,omitempty"`
	Dir        string   `json:"dir,omitempty"`
	ExitCode   int      `json:"exitCode,omitempty"`
	DurationMS int64    `json:"durationMs"`
	Reason     string   `json:"reason,omitempty"`
	Output     string   `json:"output,omitempty"`
	Truncated  bool     `json:"truncated,omitempty"`
}

// Result is the full run output.
type Result struct {
	Root       string        `json:"root"`
	Stacks     []Stack       `json:"stacks"`
	Probes     []ProbeResult `json:"probes"`
	Passed     int           `json:"passed"`
	Failed     int           `json:"failed"`
	Skipped    int           `json:"skipped"`
	DurationMS int64         `json:"durationMs"`
	Status     string        `json:"status"` // passed|failed
}

// ExitCode maps the aggregate status to a process exit code.
func (r Result) ExitCode() int {
	if r.Failed > 0 {
		return 1
	}
	return 0
}

// Status values for ProbeResult and Result.
const (
	StatusPassed  = "passed"
	StatusFailed  = "failed"
	StatusSkipped = "skipped"
)
