package smartci

import (
	"encoding/json"
	"strings"
)

func nodeProbes() []Probe {
	return []Probe{
		{
			ID:          "node-test",
			Stack:       StackNode,
			Title:       "Node tests",
			Description: "Runs the package.json test script with the detected package manager.",
			Select:      selectNodeTest,
		},
		{
			ID:          "node-lint",
			Stack:       StackNode,
			Title:       "Node lint",
			Description: "Runs the package.json lint script when one is defined.",
			Select:      selectNodeLint,
		},
		{
			ID:          "node-typecheck",
			Stack:       StackNode,
			Title:       "Node type check",
			Description: "Runs the typecheck script or tsc --noEmit for TypeScript projects.",
			Select:      selectNodeTypecheck,
		},
	}
}

type nodePackage struct {
	Scripts map[string]string `json:"scripts"`
}

func readNodePackage(f *Facts) (dir string, scripts map[string]string, ok bool) {
	manifest := f.FirstBase("package.json")
	if manifest == "" {
		return "", nil, false
	}
	data, read := f.Read(manifest)
	if !read {
		return DirOf(manifest), nil, false
	}
	var pkg nodePackage
	if err := json.Unmarshal(data, &pkg); err != nil {
		return DirOf(manifest), nil, false
	}
	return DirOf(manifest), pkg.Scripts, true
}

func nodeManager(f *Facts, dir string) string {
	has := func(name string) bool {
		if dir != "" && f.Has(dir+"/"+name) {
			return true
		}
		if dir == "" && f.Has(name) {
			return true
		}
		return len(f.FindBase(name)) > 0
	}
	switch {
	case has("pnpm-lock.yaml"):
		return "pnpm"
	case has("bun.lock") || has("bun.lockb"):
		return "bun"
	case has("yarn.lock"):
		return "yarn"
	default:
		return "npm"
	}
}

func nodeScriptArgv(manager, script string) []string {
	switch manager {
	case "pnpm":
		return []string{"pnpm", "run", script}
	case "yarn":
		return []string{"yarn", script}
	case "bun":
		return []string{"bun", "run", script}
	default:
		if script == "test" {
			return []string{"npm", "test"}
		}
		return []string{"npm", "run", script}
	}
}

func selectNodeTest(f *Facts, tools ToolLookup) Selection {
	dir, scripts, ok := readNodePackage(f)
	if !ok {
		return Selection{}
	}
	testScript := scripts["test"]
	if strings.TrimSpace(testScript) == "" ||
		strings.Contains(strings.ToLower(testScript), "no test specified") {
		return Selection{}
	}
	manager := nodeManager(f, dir)
	if !tools.Has(manager) {
		return Selection{
			Applies: true,
			Reason:  "package.json has a test script but " + manager + " is not installed",
		}
	}
	return Selection{
		Applies: true,
		Command: cmd(dir, nodeScriptArgv(manager, "test")...),
		Reason:  manager + " test script detected",
	}
}

func selectNodeLint(f *Facts, tools ToolLookup) Selection {
	dir, scripts, ok := readNodePackage(f)
	if !ok {
		return Selection{}
	}
	if strings.TrimSpace(scripts["lint"]) == "" {
		return Selection{}
	}
	manager := nodeManager(f, dir)
	if !tools.Has(manager) {
		return Selection{
			Applies: true,
			Reason:  "package.json has a lint script but " + manager + " is not installed",
		}
	}
	return Selection{
		Applies: true,
		Command: cmd(dir, nodeScriptArgv(manager, "lint")...),
		Reason:  "package.json lint script detected",
	}
}

func selectNodeTypecheck(f *Facts, tools ToolLookup) Selection {
	dir, scripts, ok := readNodePackage(f)
	if ok {
		for _, name := range []string{"typecheck", "type-check"} {
			if strings.TrimSpace(scripts[name]) == "" {
				continue
			}
			manager := nodeManager(f, dir)
			if !tools.Has(manager) {
				return Selection{
					Applies: true,
					Reason:  "package.json has a " + name + " script but " + manager + " is not installed",
				}
			}
			return Selection{
				Applies: true,
				Command: cmd(dir, nodeScriptArgv(manager, name)...),
				Reason:  "package.json " + name + " script detected",
			}
		}
	}
	tsconfig := f.FirstBase("tsconfig.json")
	if tsconfig == "" {
		return Selection{}
	}
	if !tools.Has("tsc") {
		return Selection{
			Applies: true,
			Reason:  "tsconfig.json detected but tsc is not installed",
		}
	}
	return Selection{
		Applies: true,
		Command: cmd(DirOf(tsconfig), "tsc", "--noEmit"),
		Reason:  "tsconfig.json detected",
	}
}
