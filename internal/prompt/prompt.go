// Package prompt provides reproducible prompt templates for headless runs.
//
// Templates are Markdown files with optional frontmatter:
//
//	---
//	name: review
//	description: Review a pull request diff for correctness and scope
//	agent: reviewer
//	model: opencode-go/deepseek-v4.1-flash
//	---
//	## Task
//	...
//
// Rendering uses text/template with a small, dependency-free function set.
// The same file is linted by `opencode-ci prompt lint`, which encodes the
// efficiency rules this project recommends (explicit output contract,
// constraints, no whole-repo reads, no placeholders, no secrets).
package prompt

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/template"
	"time"
	"unicode/utf8"

	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
)

// Preamble is prepended to rendered prompts unless the caller opts out. It
// encodes the CI contract that makes runs deterministic and cheap, and the
// anti-slop invariants every run must hold regardless of its template.
const Preamble = `You are running headlessly in CI. Do not ask questions or wait for confirmation.
Make reasonable decisions, state assumptions briefly, and keep changes minimal.
Do not touch unrelated files, do not reformat code you did not change, and do
not add dependencies unless the task requires it. Every new file, helper, or
abstraction must be required by the task; prefer deleting over adding. Do not
leave plan or scratch files, commented-out code, or comments that restate the
code. Never swallow an error or silently substitute a default. If tests exist,
run the relevant ones and report the exact command and result; never claim a
check passed without running it. End with a short structured summary (what
changed, how it was verified, anything left undone).
`

// Template is a parsed prompt template.
type Template struct {
	Name        string
	Description string
	Agent       string
	Model       string
	Body        string
	Path        string
}

// ContextFile is one file injected into a rendered prompt.
type ContextFile struct {
	Path    string
	Content string
}

// RenderOptions controls prompt assembly.
type RenderOptions struct {
	Vars            map[string]string
	Context         []ContextFile
	Diff            string
	Repo            string
	MaxContextBytes int
	NoPreamble      bool
	Now             time.Time
}

// LoadFile parses one template file.
func LoadFile(path string) (Template, error) {
	data, err := safeio.ReadFile(path, safeio.MaxPromptBytes)
	if err != nil {
		return Template{}, fmt.Errorf("prompt: read %s: %w", path, err)
	}
	t, err := Parse(string(data))
	if err != nil {
		return Template{}, fmt.Errorf("prompt: parse %s: %w", path, err)
	}
	t.Path = path
	if t.Name == "" {
		t.Name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	return t, nil
}

// Parse parses a template body with optional frontmatter.
func Parse(raw string) (Template, error) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	t := Template{}
	body := raw
	if strings.HasPrefix(raw, "---\n") {
		rest := raw[len("---\n"):]
		idx := strings.Index(rest, "\n---")
		if idx < 0 {
			return t, errors.New("unterminated frontmatter")
		}
		front := rest[:idx]
		body = strings.TrimPrefix(rest[idx+len("\n---"):], "\n")
		for _, line := range strings.Split(front, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, val, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			key = strings.TrimSpace(key)
			val = strings.Trim(strings.TrimSpace(val), `"'`)
			switch key {
			case "name":
				t.Name = val
			case "description":
				t.Description = val
			case "agent":
				t.Agent = val
			case "model":
				t.Model = val
			}
		}
	}
	t.Body = body
	return t, nil
}

// LoadDir loads every *.md template in a directory, sorted by name.
func LoadDir(dir string) ([]Template, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("prompt: read dir %s: %w", dir, err)
	}
	var out []Template
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		t, err := LoadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Render assembles the final prompt: preamble, rendered body, then context and
// diff sections. The context budget is shared across files, and truncation is
// explicit so the model knows content was omitted.
func Render(t Template, opts RenderOptions) (string, error) {
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if opts.Vars == nil {
		opts.Vars = map[string]string{}
	}

	ctx := make([]map[string]string, 0, len(opts.Context))
	for _, f := range opts.Context {
		ctx = append(ctx, map[string]string{"Path": f.Path, "Content": f.Content})
	}
	data := map[string]any{
		"Vars":     opts.Vars,
		"Repo":     opts.Repo,
		"Now":      opts.Now,
		"Context":  ctx,
		"Diff":     opts.Diff,
		"Preamble": Preamble,
	}
	for k, v := range opts.Vars {
		data[k] = v
	}

	tmpl, err := template.New(t.Name).Funcs(funcs()).Option("missingkey=zero").Parse(t.Body)
	if err != nil {
		return "", fmt.Errorf("prompt: template %s: %w", t.Name, err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("prompt: render %s: %w", t.Name, err)
	}
	out := strings.TrimSpace(buf.String())

	var sections []string
	if len(opts.Context) > 0 && !strings.Contains(t.Body, ".Context") {
		sections = append(sections, renderContext(opts.Context, opts.MaxContextBytes))
	}
	if strings.TrimSpace(opts.Diff) != "" && !strings.Contains(t.Body, ".Diff") {
		sections = append(sections, "## Diff\n\n```diff\n"+truncate(strings.TrimSpace(opts.Diff), opts.MaxContextBytes)+"\n```")
	}

	var b strings.Builder
	if !opts.NoPreamble && !strings.Contains(t.Body, ".Preamble") {
		b.WriteString(strings.TrimSpace(Preamble))
		b.WriteString("\n\n")
	}
	b.WriteString(out)
	for _, s := range sections {
		if s == "" {
			continue
		}
		b.WriteString("\n\n")
		b.WriteString(s)
	}
	b.WriteString("\n")
	return b.String(), nil
}

func renderContext(files []ContextFile, maxBytes int) string {
	var b strings.Builder
	b.WriteString("## Repository context\n")
	b.WriteString("\nThe following files are provided for reference. Do not assume anything\nabout files that were not included.\n")
	for _, f := range files {
		content := truncate(strings.TrimRight(f.Content, "\n"), maxBytes)
		fmt.Fprintf(&b, "\n### %s\n\n```\n%s\n```\n", f.Path, content)
	}
	return strings.TrimRight(b.String(), "\n")
}

func truncate(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	// Do not split a UTF-8 code point: template output is copied into a
	// prompt that agents read as text, and invalid bytes make it unreliable.
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n… [truncated]"
}

func funcs() template.FuncMap {
	return template.FuncMap{
		"default": func(def, val any) any {
			if val == nil {
				return def
			}
			if s, ok := val.(string); ok && strings.TrimSpace(s) == "" {
				return def
			}
			return val
		},
		"join":   strings.Join,
		"trim":   strings.TrimSpace,
		"upper":  strings.ToUpper,
		"lower":  strings.ToLower,
		"indent": func(n int, s string) string { return indent(n, s) },
		"code":   func(s string) string { return "```\n" + s + "\n```" },
		"list":   func(v ...string) []string { return v },
	}
}

func indent(n int, s string) string {
	if n < 0 {
		// A template can pass an arbitrary value here; strings.Repeat panics
		// on a negative count, which would crash the whole run instead of
		// returning a render error.
		n = 0
	}
	pad := strings.Repeat(" ", n)
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = pad + lines[i]
	}
	return strings.Join(lines, "\n")
}
