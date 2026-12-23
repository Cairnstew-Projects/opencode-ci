package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSmartciScript(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestSmartciList(t *testing.T) {
	code, out, stderr := runCLI(t, "smartci", "list")
	if code != 0 {
		t.Fatalf("list failed: code=%d stderr=%s", code, stderr)
	}
	for _, want := range []string{"python-lint", "nix-flake-check", "go-test"} {
		if !strings.Contains(out, want) {
			t.Errorf("list missing %q:\n%s", want, out)
		}
	}

	code, out, stderr = runCLI(t, "smartci", "list", "--json")
	if code != 0 {
		t.Fatalf("list --json failed: code=%d stderr=%s", code, stderr)
	}
	var probes []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(out), &probes); err != nil {
		t.Fatalf("invalid list JSON: %v\n%s", err, out)
	}
	if len(probes) == 0 || probes[0].ID != "python-lint" {
		t.Errorf("unexpected probes: %+v", probes)
	}
}

func TestSmartciPlanDetectsStacksAndWritesOutputs(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "flake.nix", "{ }\n")
	bin := t.TempDir()
	writeSmartciScript(t, bin, "nix", "exit 0")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	output := filepath.Join(t.TempDir(), "output")
	t.Setenv("GITHUB_OUTPUT", output)

	code, out, stderr := runCLI(t, "smartci", "plan", "--path", root, "--json")
	if code != 0 {
		t.Fatalf("plan failed: code=%d stderr=%s", code, stderr)
	}
	var plan struct {
		Stacks []struct {
			ID string `json:"id"`
		} `json:"stacks"`
		Probes []struct {
			ID       string `json:"id"`
			Runnable bool   `json:"runnable"`
			Command  struct {
				Argv []string `json:"argv"`
			} `json:"command"`
		} `json:"probes"`
	}
	if err := json.Unmarshal([]byte(out), &plan); err != nil {
		t.Fatalf("invalid plan JSON: %v\n%s", err, out)
	}
	if len(plan.Probes) != 1 || plan.Probes[0].ID != "nix-flake-check" || !plan.Probes[0].Runnable {
		t.Fatalf("unexpected probes: %+v", plan.Probes)
	}
	if strings.Join(plan.Probes[0].Command.Argv, " ") != "nix flake check --no-build" {
		t.Errorf("command = %v", plan.Probes[0].Command.Argv)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"smartci_has_nix=true", "smartci_has_python=false", "smartci_probes=nix-flake-check"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("GITHUB_OUTPUT missing %q:\n%s", want, data)
		}
	}
}

func TestSmartciRunReportsFailureExitCode(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "flake.nix", "{ }\n")
	output := filepath.Join(t.TempDir(), "output")
	t.Setenv("GITHUB_OUTPUT", output)

	bin := t.TempDir()
	writeSmartciScript(t, bin, "nix", "echo 'flake check failed'; exit 2")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	code, out, _ := runCLI(t, "smartci", "run", "--path", root, "--out", filepath.Join(t.TempDir(), "report.md"), "--no-github")
	if code != 1 {
		t.Fatalf("want exit 1 from failing probe, got %d: %s", code, out)
	}

	code, out, stderr := runCLI(t, "smartci", "run", "--path", root, "--json")
	if code != 1 {
		t.Fatalf("want exit 1, got %d (%s)", code, stderr)
	}
	if err := json.Unmarshal([]byte(out), &struct {
		Status string `json:"status"`
	}{}); err != nil {
		t.Fatalf("run --json emitted invalid JSON: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"status": "failed"`) || !strings.Contains(out, "flake check failed") {
		t.Errorf("unexpected run JSON:\n%s", out)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"smartci_status=failed", "smartci_failed=1", "smartci_failed_probes=nix-flake-check"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("GITHUB_OUTPUT missing %q:\n%s", want, data)
		}
	}
}

func TestSmartciRunMissingToolSkipsByDefault(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "flake.nix", "{ }\n")
	emptyBin := t.TempDir()
	t.Setenv("PATH", emptyBin)
	code, out, stderr := runCLI(t, "smartci", "run", "--path", root, "--json", "--no-github")
	if code != 0 {
		t.Fatalf("missing tool should skip, not fail: code=%d stderr=%s out=%s", code, stderr, out)
	}
	if !strings.Contains(out, `"skipped": 1`) || !strings.Contains(out, "nix is not installed") {
		t.Errorf("unexpected skip result:\n%s", out)
	}
	code, _, _ = runCLI(t, "smartci", "run", "--path", root, "--json", "--no-github", "--fail-on-missing-tools")
	if code != 1 {
		t.Fatalf("--fail-on-missing-tools should fail, got %d", code)
	}
}

func TestSmartciConfigOverridesAndPreSubcommandConfig(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "flake.nix", "{ }\n")
	bin := t.TempDir()
	writeSmartciScript(t, bin, "nix", "exit 0")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := writeFile(t, t.TempDir(), "ci.json", `{"smartci":{"disable":["nix"]}}`)

	code, out, stderr := runCLI(t, "smartci", "--config", cfg, "plan", "--path", root, "--json", "--no-github")
	if code != 0 {
		t.Fatalf("plan failed: code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(out, `"probes": []`) {
		t.Errorf("config disable did not filter probes:\n%s", out)
	}

	code, out, stderr = runCLI(t, "smartci", "plan", "--path", root, "--only", "nix-flake-check", "--json", "--no-github")
	if code != 0 {
		t.Fatalf("plan --only failed: code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(out, "nix-flake-check") {
		t.Errorf("--only filter missing probe:\n%s", out)
	}
}

func TestSmartciEmptyProjectAndUsage(t *testing.T) {
	root := t.TempDir()
	code, out, stderr := runCLI(t, "smartci", "plan", "--path", root, "--no-github")
	if code != 0 {
		t.Fatalf("empty plan failed: code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(out, "Detected stacks: none") {
		t.Errorf("unexpected plan:\n%s", out)
	}
	if code, _, _ := runCLI(t, "smartci"); code != 2 {
		t.Errorf("missing subcommand exit = %d, want 2", code)
	}
	if code, _, _ := runCLI(t, "smartci", "bogus"); code != 2 {
		t.Errorf("unknown subcommand exit = %d, want 2", code)
	}
}
