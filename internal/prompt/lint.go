package prompt

import (
	"fmt"
	"regexp"
	"strings"
)

// Finding is one lint result.
type Finding struct {
	Path     string `json:"path"`
	Line     int    `json:"line,omitempty"`
	Rule     string `json:"rule"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// Lint applies the efficiency/consistency rules to one template.
func Lint(t Template) []Finding {
	var out []Finding
	add := func(rule, severity, msg string, line int) {
		out = append(out, Finding{Path: t.Path, Line: line, Rule: rule, Severity: severity, Message: msg})
	}
	if strings.TrimSpace(t.Description) == "" {
		add("frontmatter-description", "error", "template has no description; add `description:` to the frontmatter", 1)
	}
	if !hasHeading(t.Body, "Task", "Goal", "Objective") {
		add("task-section", "error", "template has no `## Task`/`## Goal` section", 1)
	}
	if !hasHeading(t.Body, "Output", "Outputs", "Deliverable") && !regexp.MustCompile(`(?i)\b(return|respond with|output)\b`).MatchString(t.Body) {
		add("output-contract", "warn", "no explicit output contract; state exactly what the model must return", 1)
	}
	if !hasHeading(t.Body, "Constraints", "Rules", "Guardrails") && !regexp.MustCompile(`(?i)\bdo not\b`).MatchString(t.Body) {
		add("constraints", "warn", "no constraints section; list what must not change", 1)
	}
	for _, needle := range []string{"TODO", "FIXME", "<insert", "REPLACE_ME"} {
		if line := lineOf(t.Body, needle); line > 0 {
			add("placeholder", "error", "unresolved placeholder "+needle, line)
		}
	}
	for _, needle := range []string{"entire repository", "read all files", "whole repository", "whole repo", "all files in the repo"} {
		if line := lineOfFold(t.Body, needle); line > 0 {
			add("whole-repo", "warn", "asks for whole-repo context; prefer a diff or a named file list for cost and focus", line)
		}
	}
	for _, pat := range []string{`sk-[A-Za-z0-9]{16,}`, `ghp_[A-Za-z0-9]{20,}`, `github_pat_[A-Za-z0-9_]{20,}`, `AKIA[0-9A-Z]{16}`, `-----BEGIN [A-Z ]*PRIVATE KEY-----`} {
		if loc := regexp.MustCompile(pat).FindStringIndex(t.Body); loc != nil {
			add("secret-pattern", "error", "possible committed secret; remove it from the template", lineAt(t.Body, loc[0]))
		}
	}
	for _, needle := range []string{"maybe", "perhaps", "if you want", "try to"} {
		if line := lineOfFold(t.Body, needle); line > 0 {
			add("vague-language", "warn", "vague instruction \""+needle+"\"; make the requirement deterministic", line)
		}
	}
	if len(t.Body) > 64*1024 {
		add("oversize", "warn", fmt.Sprintf("template is %d bytes; large prompts cost more and drift", len(t.Body)), 1)
	}
	return out
}

func hasHeading(body string, names ...string) bool {
	lines := strings.Split(body, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(strings.TrimLeft(line, "#"))
		for _, name := range names {
			if strings.EqualFold(line, name) {
				return true
			}
		}
	}
	return false
}

func lineOf(body, needle string) int {
	idx := strings.Index(body, needle)
	if idx < 0 {
		return 0
	}
	return lineAt(body, idx)
}

func lineOfFold(body, needle string) int {
	idx := strings.Index(strings.ToLower(body), strings.ToLower(needle))
	if idx < 0 {
		return 0
	}
	return lineAt(body, idx)
}

func lineAt(body string, idx int) int {
	return strings.Count(body[:idx], "\n") + 1
}
