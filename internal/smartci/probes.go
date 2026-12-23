package smartci

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// AllProbes returns the registered modular probes in stable order.
func AllProbes() []Probe {
	var out []Probe
	out = append(out, pythonProbes()...)
	out = append(out, nixProbes()...)
	out = append(out, goProbes()...)
	out = append(out, nodeProbes()...)
	out = append(out, rustProbes()...)
	out = append(out, shellProbes()...)
	out = append(out, terraformProbes()...)
	out = append(out, dockerProbes()...)
	out = append(out, githubActionsProbes()...)
	return out
}

// KnownIDs returns every selectable stack and probe id for config validation.
func KnownIDs() map[string]struct{} {
	out := map[string]struct{}{}
	for _, id := range StackIDs() {
		out[id] = struct{}{}
	}
	for _, p := range AllProbes() {
		out[p.ID] = struct{}{}
	}
	return out
}

// pathLookup is the real ToolLookup backed by exec.LookPath.
type pathLookup struct{}

func (pathLookup) Has(name string) bool {
	if strings.TrimSpace(name) == "" {
		return false
	}
	_, err := exec.LookPath(name)
	return err == nil
}

func detectPython(f *Facts) []string {
	manifests := []string{
		"pyproject.toml", "setup.py", "setup.cfg", "requirements.txt",
		"requirements-dev.txt", "Pipfile", "poetry.lock", "uv.lock",
		"pytest.ini", "tox.ini", "mypy.ini", ".pylintrc", "pylintrc",
		"ruff.toml", ".ruff.toml", ".flake8", "manage.py",
	}
	var ev []string
	for _, name := range manifests {
		ev = append(ev, f.FindBase(name)...)
	}
	if len(ev) > 0 {
		return limitEvidence(ev, 5)
	}
	if n := f.CountExt(".py"); n > 0 {
		return []string{plural(n, ".py file")}
	}
	return nil
}

func detectNix(f *Facts) []string {
	var ev []string
	ev = append(ev, f.FindBase("flake.nix")...)
	ev = append(ev, f.FindBase("flake.lock")...)
	if n := f.CountExt(".nix"); n > 0 {
		ev = append(ev, plural(n, ".nix file"))
	}
	return limitEvidence(ev, 5)
}

func detectGo(f *Facts) []string {
	var ev []string
	ev = append(ev, f.FindBase("go.mod")...)
	ev = append(ev, f.FindBase("go.work")...)
	if len(ev) > 0 {
		return limitEvidence(ev, 5)
	}
	if n := f.CountExt(".go"); n > 0 {
		return []string{plural(n, ".go file")}
	}
	return nil
}

func detectNode(f *Facts) []string {
	var ev []string
	ev = append(ev, f.FindBase("package.json")...)
	for _, lock := range []string{"pnpm-lock.yaml", "yarn.lock", "bun.lock", "bun.lockb", "package-lock.json"} {
		ev = append(ev, f.FindBase(lock)...)
	}
	if len(ev) > 0 {
		return limitEvidence(ev, 5)
	}
	if f.CountExt(".ts")+f.CountExt(".tsx")+f.CountExt(".js")+f.CountExt(".jsx") > 0 {
		return []string{"JavaScript/TypeScript sources"}
	}
	return nil
}

func detectRust(f *Facts) []string {
	var ev []string
	ev = append(ev, f.FindBase("Cargo.toml")...)
	if len(ev) > 0 {
		return limitEvidence(ev, 5)
	}
	if n := f.CountExt(".rs"); n > 0 {
		return []string{plural(n, ".rs file")}
	}
	return nil
}

func detectShell(f *Facts) []string {
	n := f.CountExt(".sh")
	if n == 0 {
		for _, rel := range f.Files {
			if filepath.Ext(rel) == "" && isShellShebang(f, rel) {
				n++
			}
		}
	}
	if n == 0 {
		return nil
	}
	return []string{plural(n, "shell script")}
}

func isShellShebang(f *Facts, rel string) bool {
	data, ok := f.Read(rel)
	if !ok {
		return false
	}
	line := string(data)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	if !strings.HasPrefix(line, "#!") {
		return false
	}
	for _, name := range []string{"sh", "bash", "zsh", "ksh", "dash", "fish"} {
		if strings.Contains(line, name) {
			return true
		}
	}
	return false
}

func detectTerraform(f *Facts) []string {
	if n := f.CountExt(".tf"); n > 0 {
		return []string{plural(n, ".tf file")}
	}
	return nil
}

func detectDocker(f *Facts) []string {
	var ev []string
	for _, name := range []string{"Dockerfile", "Containerfile"} {
		ev = append(ev, f.FindBase(name)...)
	}
	for _, rel := range f.Files {
		base := strings.ToLower(filepath.Base(rel))
		if strings.HasSuffix(base, ".dockerfile") {
			ev = append(ev, rel)
		}
	}
	return limitEvidence(ev, 5)
}

func detectGitHubActions(f *Facts) []string {
	return limitEvidence(f.FindMatching(func(rel string) bool {
		if !strings.HasPrefix(rel, ".github/workflows/") {
			return false
		}
		ext := strings.ToLower(filepath.Ext(rel))
		return ext == ".yml" || ext == ".yaml"
	}), 5)
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// cmd builds a Command with the tool name recorded from argv[0].
func cmd(dir string, argv ...string) Command {
	if len(argv) == 0 {
		return Command{Dir: dir}
	}
	return Command{Argv: argv, Dir: dir, Tool: argv[0]}
}

func hasAny(tools ToolLookup, names ...string) string {
	for _, n := range names {
		if tools.Has(n) {
			return n
		}
	}
	return ""
}

func containsAny(text string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(text, n) {
			return true
		}
	}
	return false
}
