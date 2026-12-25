package smartci

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeTools map[string]bool

func (t fakeTools) Has(name string) bool { return t[name] }

func writeProjectFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func planFor(t *testing.T, files map[string]string, tools fakeTools, cfg Config) Plan {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		writeProjectFile(t, root, rel, body)
	}
	if cfg.Timeout == "" {
		cfg.Timeout = "10m"
	}
	plan, err := PlanFor(root, cfg, tools)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func probeByID(plan Plan, id string) (PlannedProbe, bool) {
	for _, p := range plan.Probes {
		if p.ID == id {
			return p, true
		}
	}
	return PlannedProbe{}, false
}

func probeByIDHas(plan Plan, id string) bool {
	_, ok := probeByID(plan, id)
	return ok
}

func TestDetectStacksFromEvidence(t *testing.T) {
	root := t.TempDir()
	writeProjectFile(t, root, "pyproject.toml", "[project]\nname = \"demo\"\n")
	writeProjectFile(t, root, "flake.nix", "{ }\n")
	writeProjectFile(t, root, "scripts/run.sh", "#!/usr/bin/env bash\necho ok\n")
	writeProjectFile(t, root, "node_modules/pkg/index.js", "ignored()\n")
	writeProjectFile(t, root, ".github/workflows/ci.yml", "name: ci\n")

	f, err := Detect(root)
	if err != nil {
		t.Fatal(err)
	}
	stacks := DetectStacks(f)
	ids := map[string]Stack{}
	for _, s := range stacks {
		ids[s.ID] = s
	}
	for _, want := range []string{StackPython, StackNix, StackShell, StackGitHubActions} {
		if _, ok := ids[want]; !ok {
			t.Errorf("stack %s not detected in %+v", want, stacks)
		}
	}
	if _, ok := ids[StackGo]; ok {
		t.Errorf("go should not be detected: %+v", stacks)
	}
	if _, ok := ids[StackNode]; ok {
		t.Errorf("node should not be detected (node_modules is skipped): %+v", stacks)
	}
	if _, ok := ids[StackShell]; !ok || len(ids[StackShell].Evidence) == 0 {
		t.Errorf("shell scripts should be detected: %+v", stacks)
	}
	if len(ids[StackPython].Evidence) == 0 || ids[StackPython].Evidence[0] != "pyproject.toml" {
		t.Errorf("python evidence = %v", ids[StackPython].Evidence)
	}
}

func TestFactsReadRejectsSymlinksAndOversizedFiles(t *testing.T) {
	root := t.TempDir()
	writeProjectFile(t, root, "good.toml", "ok = true\n")
	writeProjectFile(t, root, "big.toml", strings.Repeat("x", MaxManifestBytes+1))
	outside := filepath.Join(t.TempDir(), "outside.toml")
	if err := os.WriteFile(outside, []byte("outside = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link.toml")); err != nil {
		t.Logf("symlinks unavailable: %v", err)
	}
	f, err := Detect(root)
	if err != nil {
		t.Fatal(err)
	}
	if data, ok := f.Read("good.toml"); !ok || string(data) != "ok = true\n" {
		t.Fatalf("regular manifest unreadable: ok=%v data=%q", ok, data)
	}
	if _, ok := f.Read("big.toml"); ok {
		t.Fatal("oversized manifest should not be read")
	}
	if _, ok := f.Read("link.toml"); ok {
		t.Fatal("symlink manifest should not be read")
	}
}

func TestPythonStackRequiresProjectManifest(t *testing.T) {
	plan := planFor(t, map[string]string{"scripts/helper.py": "print('hi')\n"}, fakeTools{"ruff": true}, Config{})
	if _, ok := probeByID(plan, "python-lint"); ok {
		t.Errorf("loose .py files should not select python-lint: %+v", plan.Probes)
	}
	for _, st := range plan.Stacks {
		if st.ID == StackPython {
			t.Errorf("loose .py files should not detect a python project: %+v", st)
		}
	}
}

func TestDetectionSkipsToolStateTemplatesAndLooseScripts(t *testing.T) {
	plan := planFor(t, map[string]string{
		".opencode/pyproject.toml": "[project]\nname = \"tool-state\"\n",
		"templates/ruff.toml":      "line-length = 100\n",
		"scripts/helper.js":        "console.log('hi')\n",
	}, fakeTools{"ruff": true}, Config{})
	if len(plan.Stacks) != 0 || len(plan.Probes) != 0 {
		t.Errorf("skipped dirs or loose JS selected stacks/probes: %+v", plan)
	}
}

func TestPythonLintUsesOnlyConfiguredLinter(t *testing.T) {
	files := map[string]string{
		"pyproject.toml": "[tool.pylint]\ndisable = [\"C0114\"]\n",
		"src/app.py":     "print('hi')\n",
	}
	plan := planFor(t, files, fakeTools{"pylint": true, "ruff": true}, Config{})
	p, ok := probeByID(plan, "python-lint")
	if !ok || !p.Runnable {
		t.Fatalf("python-lint not runnable: %+v", plan.Probes)
	}
	if strings.Join(p.Command.Argv, " ") != "pylint ." {
		t.Errorf("argv = %v, want pylint .", p.Command.Argv)
	}
	if !strings.Contains(p.Reason, "project config") {
		t.Errorf("reason = %q", p.Reason)
	}

	// A different linter being installed must not override the configured one.
	missing := planFor(t, files, fakeTools{"ruff": true}, Config{})
	mp, ok := probeByID(missing, "python-lint")
	if !ok || mp.Runnable {
		t.Errorf("missing configured linter should be listed as skipped: %+v", mp)
	}
	if !strings.Contains(mp.Reason, "pylint configured but not installed") {
		t.Errorf("missing reason = %q", mp.Reason)
	}

	// No linter configuration means the lint probe is not selected at all.
	unconfigured := map[string]string{
		"pyproject.toml": "[project]\nname = \"demo\"\n",
		"src/app.py":     "print('hi')\n",
	}
	if p := planFor(t, unconfigured, fakeTools{"ruff": true, "pylint": true}, Config{}); probeByIDHas(p, "python-lint") {
		t.Errorf("unconfigured linter should not be selected: %+v", p.Probes)
	}

	ruffPlan := planFor(t, map[string]string{
		"pyproject.toml": "[tool.ruff]\nline-length = 100\n",
		"src/app.py":     "print('hi')\n",
	}, fakeTools{"ruff": true}, Config{})
	rp, ok := probeByID(ruffPlan, "python-lint")
	if !ok || strings.Join(rp.Command.Argv, " ") != "ruff check --extend-exclude *.ipynb ." {
		t.Errorf("ruff probe = %+v", rp)
	}
}

func TestPythonTestsSelection(t *testing.T) {
	files := map[string]string{
		"pyproject.toml":    "[tool.pytest.ini_options]\n",
		"tests/test_app.py": "def test_ok():\n    assert True\n",
	}
	plan := planFor(t, files, fakeTools{"pytest": true, "python3": true}, Config{})
	p, ok := probeByID(plan, "python-tests")
	if !ok || !p.Runnable || strings.Join(p.Command.Argv, " ") != "python3 -m pytest -q" {
		t.Fatalf("python-tests = %+v", p)
	}

	// Without python3/python the bare pytest entry point remains the fallback.
	bare := planFor(t, files, fakeTools{"pytest": true}, Config{})
	bp, ok := probeByID(bare, "python-tests")
	if !ok || strings.Join(bp.Command.Argv, " ") != "pytest -q" {
		t.Fatalf("bare python-tests = %+v", bp)
	}

	noLock := planFor(t, files, fakeTools{"uv": true}, Config{})
	up, _ := probeByID(noLock, "python-tests")
	if up.Runnable {
		t.Errorf("python-tests without uv.lock should not run via uv: %+v", up)
	}

	withLock := map[string]string{
		"uv.lock":        "version = 1\n",
		"pyproject.toml": "[project]\nname = \"demo\"\n",
		"test_demo.py":   "def test_ok():\n    assert True\n",
	}
	uvLock := planFor(t, withLock, fakeTools{"uv": true, "pytest": true, "python3": true}, Config{})
	ulp, ok := probeByID(uvLock, "python-tests")
	if !ok || !ulp.Runnable || strings.Join(ulp.Command.Argv, " ") != "uv run python -m pytest -q" {
		t.Fatalf("uv python-tests = %+v", ulp)
	}

	withPoetry := map[string]string{
		"poetry.lock":     "[[package]]\nname = \"demo\"\n",
		"pyproject.toml":  "[tool.poetry]\nname = \"demo\"\n",
		"tests/test_a.py": "def test_ok():\n    assert True\n",
	}
	poetryLock := planFor(t, withPoetry, fakeTools{"poetry": true, "pytest": true}, Config{})
	plp, ok := probeByID(poetryLock, "python-tests")
	if !ok || !plp.Runnable || strings.Join(plp.Command.Argv, " ") != "poetry run python -m pytest -q" {
		t.Fatalf("poetry python-tests = %+v", plp)
	}

	noTests := planFor(t, map[string]string{
		"pyproject.toml": "[project]\nname = \"demo\"\n",
		"src/app.py":     "x = 1\n",
	}, fakeTools{"pytest": true}, Config{})
	if _, ok := probeByID(noTests, "python-tests"); ok {
		t.Errorf("python-tests should not be selected without test files: %+v", noTests.Probes)
	}
}

func TestPythonTypesRequiresConfig(t *testing.T) {
	base := map[string]string{"pyproject.toml": "[project]\nname = \"demo\"\n", "app.py": "x = 1\n"}
	if p := planFor(t, base, fakeTools{"mypy": true}, Config{}); probeByIDHas(p, "python-types") {
		t.Errorf("no type probe expected without config: %+v", p.Probes)
	}
	withMypy := map[string]string{
		"pyproject.toml": "[tool.mypy]\nstrict = true\n",
		"app.py":         "x = 1\n",
	}
	p := planFor(t, withMypy, fakeTools{"mypy": true}, Config{})
	probe, ok := probeByID(p, "python-types")
	if !ok || strings.Join(probe.Command.Argv, " ") != "mypy ." {
		t.Fatalf("python-types = %+v", probe)
	}

	// A type-check config alone must identify a Python project now that loose
	// .py files no longer do.
	for _, tc := range []struct {
		file, body, tool, argv string
	}{
		{".mypy.ini", "[mypy]\nstrict = True\n", "mypy", "mypy ."},
		{"pyrightconfig.json", "{}\n", "pyright", "pyright"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			plan := planFor(t, map[string]string{
				tc.file:  tc.body,
				"app.py": "x = 1\n",
			}, fakeTools{tc.tool: true}, Config{})
			if !plan.HasStack(StackPython) {
				t.Errorf("type config alone did not detect python: %+v", plan.Stacks)
			}
			probe, ok := probeByID(plan, "python-types")
			if !ok || strings.Join(probe.Command.Argv, " ") != tc.argv {
				t.Errorf("python-types = %+v", probe)
			}
		})
	}
}

func TestNixFlakeProbeOnlyForNixProjects(t *testing.T) {
	nixPlan := planFor(t, map[string]string{"flake.nix": "{ }\n"}, fakeTools{"nix": true}, Config{})
	p, ok := probeByID(nixPlan, "nix-flake-check")
	if !ok || !p.Runnable || strings.Join(p.Command.Argv, " ") != "nix flake check --no-build" {
		t.Fatalf("nix-flake-check = %+v", p)
	}

	pyPlan := planFor(t, map[string]string{"pyproject.toml": "[project]\nname=\"x\"\n"}, fakeTools{"nix": true}, Config{})
	if _, ok := probeByID(pyPlan, "nix-flake-check"); ok {
		t.Errorf("nix probe selected for a python-only project: %+v", pyPlan.Probes)
	}
	if _, ok := probeByID(pyPlan, "go-test"); ok {
		t.Errorf("go probe selected for a python-only project: %+v", pyPlan.Probes)
	}

	noNix := planFor(t, map[string]string{"flake.nix": "{ }\n"}, fakeTools{}, Config{})
	np, _ := probeByID(noNix, "nix-flake-check")
	if np.Runnable || !strings.Contains(np.Reason, "nix is not installed") {
		t.Errorf("nix missing probe = %+v", np)
	}
}

func TestGoProbes(t *testing.T) {
	plan := planFor(t, map[string]string{
		"go.mod":  "module example.com/demo\n\ngo 1.23\n",
		"main.go": "package main\n",
	}, fakeTools{"go": true}, Config{})
	for _, id := range []string{"go-test", "go-vet"} {
		p, ok := probeByID(plan, id)
		if !ok || !p.Runnable {
			t.Fatalf("%s = %+v", id, p)
		}
	}
	test, _ := probeByID(plan, "go-test")
	if strings.Join(test.Command.Argv, " ") != "go test ./..." {
		t.Errorf("go-test argv = %v", test.Command.Argv)
	}
	missing := planFor(t, map[string]string{"go.mod": "module example.com/demo\n"}, fakeTools{}, Config{})
	mp, _ := probeByID(missing, "go-test")
	if mp.Runnable || !strings.Contains(mp.Reason, "go is not installed") {
		t.Errorf("go missing probe = %+v", mp)
	}
}

func TestNodeProbesDetectScriptsAndManager(t *testing.T) {
	files := map[string]string{
		"package.json":   `{"scripts":{"test":"vitest run","lint":"eslint .","typecheck":"tsc --noEmit"}}`,
		"pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
	}
	plan := planFor(t, files, fakeTools{"pnpm": true, "tsc": true}, Config{})
	for _, id := range []string{"node-test", "node-lint", "node-typecheck"} {
		p, ok := probeByID(plan, id)
		if !ok || !p.Runnable {
			t.Fatalf("%s = %+v", id, p)
		}
	}
	test, _ := probeByID(plan, "node-test")
	if strings.Join(test.Command.Argv, " ") != "pnpm run test" {
		t.Errorf("node-test argv = %v", test.Command.Argv)
	}

	placeholder := map[string]string{
		"package.json": `{"scripts":{"test":"echo \"Error: no test specified\" && exit 1"}}`,
	}
	if p := planFor(t, placeholder, fakeTools{"npm": true}, Config{}); len(p.Probes) > 0 {
		t.Errorf("placeholder test script should not select probes: %+v", p.Probes)
	}

	tsconfig := planFor(t, map[string]string{
		"package.json":  `{"scripts":{"build":"tsc"}}`,
		"tsconfig.json": "{}\n",
	}, fakeTools{"npm": true, "tsc": true}, Config{})
	tc, ok := probeByID(tsconfig, "node-typecheck")
	if !ok || strings.Join(tc.Command.Argv, " ") != "tsc --noEmit" {
		t.Errorf("tsconfig typecheck = %+v", tc)
	}
}

func TestMiscStackProbes(t *testing.T) {
	files := map[string]string{
		"deploy/run.sh":            "#!/usr/bin/env bash\necho hi\n",
		"infra/main.tf":            "terraform {}\n",
		"Dockerfile":               "FROM scratch\n",
		".github/workflows/ci.yml": "name: ci\n",
	}
	plan := planFor(t, files, fakeTools{
		"shellcheck": true, "terraform": true, "hadolint": true, "actionlint": true,
	}, Config{})
	for _, id := range []string{"shell-shellcheck", "terraform-fmt", "docker-hadolint", "actions-actionlint"} {
		p, ok := probeByID(plan, id)
		if !ok || !p.Runnable {
			t.Fatalf("%s = %+v", id, p)
		}
	}
	tf, _ := probeByID(plan, "terraform-fmt")
	if strings.Join(tf.Command.Argv, " ") != "terraform fmt -check -recursive" {
		t.Errorf("terraform argv = %v", tf.Command.Argv)
	}
	sh, _ := probeByID(plan, "shell-shellcheck")
	if strings.Join(sh.Command.Argv, " ") != "shellcheck --severity=warning deploy/run.sh" {
		t.Errorf("shellcheck argv = %v", sh.Command.Argv)
	}
}

func TestConfigDisableAndOnly(t *testing.T) {
	files := map[string]string{
		"pyproject.toml": "[project]\nname = \"demo\"\n[tool.ruff]\nline-length = 100\n",
		"flake.nix":      "{ }\n",
		"app.py":         "x = 1\n",
	}
	disabled := planFor(t, files, fakeTools{"nix": true, "ruff": true}, Config{Disable: []string{StackNix}})
	if _, ok := probeByID(disabled, "nix-flake-check"); ok {
		t.Errorf("disabled stack still selected: %+v", disabled.Probes)
	}
	if _, ok := probeByID(disabled, "python-lint"); !ok {
		t.Errorf("python-lint should remain selected: %+v", disabled.Probes)
	}
	only := planFor(t, files, fakeTools{"nix": true, "ruff": true}, Config{Only: []string{"python-lint"}})
	if len(only.Probes) != 1 || only.Probes[0].ID != "python-lint" {
		t.Errorf("only filter = %+v", only.Probes)
	}
	if err := (Config{Disable: []string{"no-such-probe"}}).Validate(); err == nil {
		t.Error("unknown probe id should fail validation")
	}
	if err := (Config{Timeout: "nonsense"}).Validate(); err == nil {
		t.Error("invalid timeout should fail validation")
	}
}

func TestStackOutputs(t *testing.T) {
	plan := planFor(t, map[string]string{"flake.nix": "{ }\n"}, fakeTools{"nix": true}, Config{})
	out := plan.StackOutputs()
	if out["smartci_has_nix"] != "true" {
		t.Errorf("smartci_has_nix = %q", out["smartci_has_nix"])
	}
	if out["smartci_has_python"] != "false" || out["smartci_has_github_actions"] != "false" {
		t.Errorf("stack booleans = %+v", out)
	}
	if out["smartci_runnable_probes"] != "nix-flake-check" {
		t.Errorf("runnable_probes = %q", out["runnable_probes"])
	}
}

func TestMarkdownDigest(t *testing.T) {
	res := Result{
		Stacks: []Stack{{ID: StackPython, Title: "Python", Evidence: []string{"pyproject.toml"}}},
		Passed: 1, Failed: 1, Skipped: 1, Status: StatusFailed,
		Probes: []ProbeResult{
			{ID: "python-lint", Stack: StackPython, Status: StatusPassed, Command: []string{"ruff", "check", "."}, DurationMS: 5},
			{ID: "python-tests", Stack: StackPython, Status: StatusFailed, Command: []string{"pytest", "-q"}, ExitCode: 1, Reason: "exited 1", Output: "1 failed"},
			{ID: "nix-flake-check", Stack: StackNix, Status: StatusSkipped, Reason: "nix is not installed"},
		},
	}
	out := Markdown(res)
	for _, want := range []string{
		"# smart-ci",
		"Detected stacks: `python` (pyproject.toml)",
		"1 passed, 1 failed, 1 skipped",
		"No model was called",
		"## Failure: `python-tests`",
		"1 failed",
		"## Skipped",
		"nix is not installed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("markdown missing %q:\n%s", want, out)
		}
	}
	plan := planFor(t, map[string]string{"flake.nix": "{ }\n"}, fakeTools{}, Config{})
	pm := PlanMarkdown(plan)
	if !strings.Contains(pm, "nix-flake-check") || !strings.Contains(pm, "_(skipped)_") {
		t.Errorf("plan markdown:\n%s", pm)
	}
	if !strings.Contains(ListMarkdown(), "python-lint") {
		t.Errorf("list markdown missing probe")
	}
}
