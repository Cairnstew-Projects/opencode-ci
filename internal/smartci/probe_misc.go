package smartci

import (
	"path/filepath"
	"strings"
)

func shellProbes() []Probe {
	return []Probe{
		{
			ID:          "shell-shellcheck",
			Stack:       StackShell,
			Title:       "ShellCheck",
			Description: "Runs shellcheck over shell scripts and shebang executables.",
			Select:      selectShellcheck,
		},
	}
}

func shellFiles(f *Facts) []string {
	var out []string
	for _, rel := range f.FindExt(".sh") {
		out = append(out, rel)
	}
	for _, rel := range f.Files {
		if filepath.Ext(rel) == "" && isShellShebang(f, rel) {
			out = append(out, rel)
		}
	}
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}

func selectShellcheck(f *Facts, tools ToolLookup) Selection {
	files := shellFiles(f)
	if len(files) == 0 {
		return Selection{}
	}
	if !tools.Has("shellcheck") {
		return Selection{
			Applies: true,
			Reason:  plural(len(files), "shell script") + " detected but shellcheck is not installed",
		}
	}
	argv := append([]string{"shellcheck"}, files...)
	return Selection{
		Applies: true,
		Command: cmd("", argv...),
		Reason:  plural(len(files), "shell script") + " detected",
	}
}

func terraformProbes() []Probe {
	return []Probe{
		{
			ID:          "terraform-fmt",
			Stack:       StackTerraform,
			Title:       "Terraform format check",
			Description: "Runs terraform fmt -check -recursive (or tofu when terraform is absent).",
			Select:      selectTerraformFmt,
		},
	}
}

func selectTerraformFmt(f *Facts, tools ToolLookup) Selection {
	files := f.FindExt(".tf")
	if len(files) == 0 {
		return Selection{}
	}
	tool := hasAny(tools, "terraform", "tofu")
	if tool == "" {
		return Selection{
			Applies: true,
			Reason:  plural(len(files), ".tf file") + " detected but terraform/tofu is not installed",
		}
	}
	return Selection{
		Applies: true,
		Command: cmd("", tool, "fmt", "-check", "-recursive"),
		Reason:  plural(len(files), ".tf file") + " detected",
	}
}

func dockerProbes() []Probe {
	return []Probe{
		{
			ID:          "docker-hadolint",
			Stack:       StackDocker,
			Title:       "Hadolint",
			Description: "Lints Dockerfiles with hadolint.",
			Select:      selectHadolint,
		},
	}
}

func dockerFiles(f *Facts) []string {
	var out []string
	for _, name := range []string{"Dockerfile", "Containerfile"} {
		out = append(out, f.FindBase(name)...)
	}
	for _, rel := range f.Files {
		if strings.HasSuffix(strings.ToLower(filepath.Base(rel)), ".dockerfile") {
			out = append(out, rel)
		}
	}
	if len(out) > 50 {
		out = out[:50]
	}
	return out
}

func selectHadolint(f *Facts, tools ToolLookup) Selection {
	files := dockerFiles(f)
	if len(files) == 0 {
		return Selection{}
	}
	if !tools.Has("hadolint") {
		return Selection{
			Applies: true,
			Reason:  plural(len(files), "Dockerfile") + " detected but hadolint is not installed",
		}
	}
	argv := append([]string{"hadolint"}, files...)
	return Selection{
		Applies: true,
		Command: cmd("", argv...),
		Reason:  plural(len(files), "Dockerfile") + " detected",
	}
}

func githubActionsProbes() []Probe {
	return []Probe{
		{
			ID:          "actions-actionlint",
			Stack:       StackGitHubActions,
			Title:       "Actionlint",
			Description: "Lints .github/workflows YAML with actionlint.",
			Select:      selectActionlint,
		},
	}
}

func selectActionlint(f *Facts, tools ToolLookup) Selection {
	files := f.FindMatching(func(rel string) bool {
		if !strings.HasPrefix(rel, ".github/workflows/") {
			return false
		}
		ext := strings.ToLower(filepath.Ext(rel))
		return ext == ".yml" || ext == ".yaml"
	})
	if len(files) == 0 {
		return Selection{}
	}
	if len(files) > 100 {
		files = files[:100]
	}
	if !tools.Has("actionlint") {
		return Selection{
			Applies: true,
			Reason:  plural(len(files), "workflow file") + " detected but actionlint is not installed",
		}
	}
	argv := append([]string{"actionlint"}, files...)
	return Selection{
		Applies: true,
		Command: cmd("", argv...),
		Reason:  plural(len(files), "workflow file") + " detected",
	}
}
