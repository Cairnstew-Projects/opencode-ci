package smartci

import (
	"path/filepath"
	"strings"
)

func pythonProbes() []Probe {
	return []Probe{
		{
			ID:          "python-lint",
			Stack:       StackPython,
			Title:       "Python lint",
			Description: "Runs the configured linter (ruff, pylint, or flake8), preferring the project's config.",
			Select:      selectPythonLint,
		},
		{
			ID:          "python-tests",
			Stack:       StackPython,
			Title:       "Python tests",
			Description: "Runs pytest when test files are present.",
			Select:      selectPythonTests,
		},
		{
			ID:          "python-types",
			Stack:       StackPython,
			Title:       "Python type check",
			Description: "Runs mypy or pyright when the project configures type checking.",
			Select:      selectPythonTypes,
		},
	}
}

// pythonRoot returns the directory of the project's Python manifest ("" for
// the repository root). Shallowest manifest wins for monorepos.
func pythonRoot(f *Facts) string {
	manifest := f.FirstNonEmpty(
		"pyproject.toml", "setup.py", "setup.cfg", "requirements.txt",
		"Pipfile", "pytest.ini", "tox.ini", "mypy.ini", ".mypy.ini", "pyrightconfig.json",
		".pylintrc", "pylintrc", "ruff.toml", ".ruff.toml", ".flake8",
	)
	if manifest == "" {
		return ""
	}
	return DirOf(manifest)
}

func pythonText(f *Facts) string {
	var b strings.Builder
	for _, rel := range f.FindBase("pyproject.toml") {
		if data, ok := f.Read(rel); ok {
			b.Write(data)
			b.WriteByte('\n')
		}
	}
	for _, name := range []string{"setup.cfg", "tox.ini"} {
		for _, rel := range f.FindBase(name) {
			if data, ok := f.Read(rel); ok {
				b.Write(data)
				b.WriteByte('\n')
			}
		}
	}
	return b.String()
}

func configuredPythonLinter(f *Facts) string {
	text := pythonText(f)
	switch {
	case len(f.FindBase("ruff.toml")) > 0 || len(f.FindBase(".ruff.toml")) > 0 ||
		strings.Contains(text, "[tool.ruff"):
		return "ruff"
	case len(f.FindBase(".pylintrc")) > 0 || len(f.FindBase("pylintrc")) > 0 ||
		strings.Contains(text, "[tool.pylint") || strings.Contains(text, "[pylint"):
		return "pylint"
	case len(f.FindBase(".flake8")) > 0 || strings.Contains(text, "[flake8"):
		return "flake8"
	default:
		return ""
	}
}

func selectPythonLint(f *Facts, tools ToolLookup) Selection {
	if len(detectPython(f)) == 0 {
		return Selection{}
	}
	// Only lint when the project configures a linter. Imposing an unconfigured
	// tool would fail repositories that never adopted it.
	configured := configuredPythonLinter(f)
	if configured == "" {
		return Selection{}
	}
	if !tools.Has(configured) {
		return Selection{
			Applies: true,
			Reason:  configured + " configured but not installed",
		}
	}
	var argv []string
	switch configured {
	case "ruff":
		// Notebook cells are generated report artifacts in many repositories;
		// lint Python sources instead so a configured ruff run stays truthful.
		argv = []string{"ruff", "check", "--extend-exclude", "*.ipynb", "."}
	case "pylint":
		argv = []string{"pylint", "."}
	case "flake8":
		argv = []string{"flake8", "."}
	}
	return Selection{
		Applies: true,
		Command: cmd(pythonRoot(f), argv...),
		Reason:  configured + " selected from project config",
	}
}

func hasPythonTests(f *Facts) bool {
	if len(f.FindBase("pytest.ini")) > 0 || strings.Contains(pythonText(f), "[tool.pytest") {
		return true
	}
	if len(f.FindBase("conftest.py")) > 0 {
		return true
	}
	for _, rel := range f.FindExt(".py") {
		base := filepath.Base(rel)
		if strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py") {
			return true
		}
		if strings.HasPrefix(rel, "tests/") || strings.HasPrefix(rel, "test/") {
			return true
		}
	}
	return false
}

func selectPythonTests(f *Facts, tools ToolLookup) Selection {
	if len(detectPython(f)) == 0 || !hasPythonTests(f) {
		return Selection{}
	}
	// Prefer the project's managed environment when a lockfile exists, so
	// imports resolve against installed dependencies rather than the global
	// interpreter the workflow happens to install pytest into.
	// `python -m pytest` puts the working directory on sys.path, so tests can
	// import repository-level helpers (tests.fakes, conftest helpers) without
	// requiring editable installation; the bare pytest entry point does not.
	if len(f.FindBase("uv.lock")) > 0 && tools.Has("uv") {
		return Selection{
			Applies: true,
			Command: cmd(pythonRoot(f), "uv", "run", "python", "-m", "pytest", "-q"),
			Reason:  "pytest via uv.lock",
		}
	}
	if len(f.FindBase("poetry.lock")) > 0 && tools.Has("poetry") {
		return Selection{
			Applies: true,
			Command: cmd(pythonRoot(f), "poetry", "run", "python", "-m", "pytest", "-q"),
			Reason:  "pytest via poetry.lock",
		}
	}
	if tools.Has("pytest") {
		argv := []string{"pytest", "-q"}
		if tools.Has("python3") {
			argv = []string{"python3", "-m", "pytest", "-q"}
		} else if tools.Has("python") {
			argv = []string{"python", "-m", "pytest", "-q"}
		}
		return Selection{
			Applies: true,
			Command: cmd(pythonRoot(f), argv...),
			Reason:  "pytest available",
		}
	}
	return Selection{
		Applies: true,
		Reason:  "pytest not installed (install pytest or uv)",
	}
}

func selectPythonTypes(f *Facts, tools ToolLookup) Selection {
	if len(detectPython(f)) == 0 {
		return Selection{}
	}
	text := pythonText(f)
	wantMypy := len(f.FindBase("mypy.ini")) > 0 || len(f.FindBase(".mypy.ini")) > 0 ||
		strings.Contains(text, "[tool.mypy")
	wantPyright := len(f.FindBase("pyrightconfig.json")) > 0 ||
		strings.Contains(text, "[tool.pyright")
	if !wantMypy && !wantPyright {
		return Selection{}
	}
	order := []string{}
	if wantMypy {
		order = append(order, "mypy")
		order = append(order, "pyright")
	} else {
		order = append(order, "pyright", "mypy")
	}
	chosen := hasAny(tools, order...)
	if chosen == "" {
		return Selection{
			Applies: true,
			Reason:  "type checker configured but not installed (tried mypy, pyright)",
		}
	}
	argv := []string{"mypy", "."}
	if chosen == "pyright" {
		argv = []string{"pyright"}
	}
	return Selection{
		Applies: true,
		Command: cmd(pythonRoot(f), argv...),
		Reason:  chosen + " selected from project config",
	}
}
