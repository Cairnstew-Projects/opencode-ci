package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/Cairnstew-Projects/opencode-ci/internal/gate"
	"github.com/Cairnstew-Projects/opencode-ci/internal/prompt"
	"github.com/Cairnstew-Projects/opencode-ci/internal/runner"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

func (a *app) cmdPrompt(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, `usage: opencode-ci prompt <list|new|render|lint> [options]

  list     list built-in and local templates
  new      scaffold a new template
  render   render a template with variables and context
  lint     check templates against the efficiency rules
`)
		return 2
	}
	switch args[0] {
	case "list":
		return a.cmdPromptList(args[1:])
	case "new":
		return a.cmdPromptNew(args[1:])
	case "render":
		return a.cmdPromptRender(args[1:])
	case "lint":
		return a.cmdPromptLint(args[1:])
	case "-h", "--help", "help":
		fmt.Fprint(a.stdout, "usage: opencode-ci prompt <list|new|render|lint> [options]\n")
		return 0
	default:
		fmt.Fprintf(a.stderr, "opencode-ci prompt: unknown subcommand %q\n", args[0])
		return 2
	}
}

func (a *app) cmdPromptList(args []string) int {
	fs := newFlagSet("prompt list", a.stderr)
	dir := fs.String("dir", "prompts", "local template directory")
	jsonOut := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	templates, err := prompt.Builtins()
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci prompt list: %v\n", err)
		return 1
	}
	if local, lerr := prompt.LoadDir(*dir); lerr == nil {
		templates = prompt.Merge(templates, local)
	}
	if *jsonOut {
		return exitOnErr(writeJSON(a.stdout, templates), a.stderr)
	}
	tw := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tAGENT\tDESCRIPTION")
	for _, t := range templates {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", t.Name, emptyDash(t.Agent), t.Description)
	}
	_ = tw.Flush()
	return 0
}

func (a *app) cmdPromptNew(args []string) int {
	fs := newFlagSet("prompt new", a.stderr)
	dir := fs.String("dir", "prompts", "directory for the new template")
	description := fs.String("description", "", "frontmatter description")
	agent := fs.String("agent", "build", "agent name (build, plan, or your own)")
	force := fs.Bool("force", false, "overwrite an existing template")
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(a.stderr, `usage: opencode-ci prompt new <name> [options]

  --dir          directory for the new template (default prompts)
  --description  frontmatter description
  --agent        agent name (default build)
  --force        overwrite an existing template`)
		return 2
	}
	name := strings.TrimSuffix(strings.TrimSpace(fs.Arg(0)), ".md")
	if !prompt.ValidName(name) {
		fmt.Fprintf(a.stderr, "opencode-ci prompt new: invalid name %q (use lower-case letters, digits, and hyphens)\n", name)
		return 2
	}
	if err := os.MkdirAll(*dir, 0o755); err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci prompt new: create %s: %v\n", *dir, err)
		return 1
	}
	path := filepath.Join(*dir, name+".md")
	if !*force {
		if _, err := os.Stat(path); err == nil {
			fmt.Fprintf(a.stderr, "opencode-ci prompt new: %s exists (use --force to overwrite)\n", path)
			return 1
		}
	}
	body := prompt.Scaffold(name, *description, *agent)
	tmpl, err := prompt.Parse(body)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci prompt new: scaffold: %v\n", err)
		return 1
	}
	tmpl.Path = path
	for _, f := range prompt.Lint(tmpl) {
		if f.Severity == "error" {
			fmt.Fprintf(a.stderr, "opencode-ci prompt new: scaffold would not lint: %s\n", f.Message)
			return 1
		}
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci prompt new: write %s: %v\n", path, err)
		return 1
	}
	render := fmt.Sprintf("opencode-ci prompt render --template %s --no-preamble", name)
	if *dir != "prompts" {
		render = fmt.Sprintf("opencode-ci prompt render --template %s --dir %s --no-preamble", name, *dir)
	}
	fmt.Fprintf(a.stdout, "created %s\n\nNext:\n  opencode-ci prompt lint --strict %s\n  %s\n", path, path, render)
	return 0
}

func (a *app) cmdPromptRender(args []string) int {
	fs := newFlagSet("prompt render", a.stderr)
	dir := fs.String("dir", "prompts", "local template directory")
	templateName := fs.String("template", "", "template name or path")
	file := fs.String("file", "", "template file path")
	out := fs.String("out", "", "write to this file instead of stdout")
	noPreamble := fs.Bool("no-preamble", false, "do not prepend the CI preamble")
	maxBytes := fs.Int("max-context-bytes", 256*1024, "per-file context truncation limit")
	var vars stringList
	fs.Var(&vars, "var", "template variable key=value (repeatable)")
	var contexts stringList
	fs.Var(&contexts, "context", "file to inject as repository context (repeatable)")
	diff := fs.String("diff", "", "diff file to inject ('-' reads stdin)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *maxBytes <= 0 {
		fmt.Fprintf(a.stderr, "opencode-ci prompt render: --max-context-bytes must be > 0, got %d\n", *maxBytes)
		return 2
	}
	if *templateName == "" && *file == "" {
		fmt.Fprintln(a.stderr, "opencode-ci prompt render: --template or --file is required")
		return 2
	}
	if *templateName != "" && *file != "" {
		fmt.Fprintln(a.stderr, "opencode-ci prompt render: use only one of --template/--file")
		return 2
	}

	var tmpl prompt.Template
	var err error
	if *file != "" {
		tmpl, err = prompt.LoadFile(*file)
	} else {
		tmpl, err = prompt.LoadNamed(*dir, *templateName)
	}
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci prompt render: %v\n", err)
		return 1
	}
	parsedVars, err := parseVars(vars)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci prompt render: %v\n", err)
		return 2
	}
	warn := func(path string) {
		fmt.Fprintf(a.stderr, "opencode-ci prompt render: context file %s not found; skipping\n", path)
	}
	renderOpts, err := promptRenderOptions(parsedVars, contexts, *diff, *maxBytes, *noPreamble, warn)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci prompt render: %v\n", err)
		return 1
	}
	rendered, err := prompt.Render(tmpl, renderOpts)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci prompt render: %v\n", err)
		return 1
	}
	if *out != "" {
		if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci prompt render: %v\n", err)
			return 1
		}
		if err := os.WriteFile(*out, []byte(rendered), 0o600); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci prompt render: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprint(a.stdout, rendered)
	return 0
}

func (a *app) cmdPromptLint(args []string) int {
	fs := newFlagSet("prompt lint", a.stderr)
	dir := fs.String("dir", "prompts", "local template directory")
	jsonOut := fs.Bool("json", false, "print JSON findings")
	strict := fs.Bool("strict", false, "treat warnings as failures")
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}

	paths := fs.Args()
	var templates []prompt.Template
	var err error
	if len(paths) == 0 {
		templates, err = prompt.Builtins()
		if err == nil && *dir != "" {
			if local, lerr := prompt.LoadDir(*dir); lerr == nil {
				templates = prompt.Merge(templates, local)
			}
		}
	} else {
		for _, path := range paths {
			st, serr := os.Stat(path)
			if serr != nil {
				fmt.Fprintf(a.stderr, "opencode-ci prompt lint: %v\n", serr)
				return 1
			}
			if st.IsDir() {
				local, lerr := prompt.LoadDir(path)
				if lerr != nil {
					err = lerr
					break
				}
				templates = append(templates, local...)
			} else {
				t, lerr := prompt.LoadFile(path)
				if lerr != nil {
					err = lerr
					break
				}
				templates = append(templates, t)
			}
		}
	}
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci prompt lint: %v\n", err)
		return 1
	}

	var findings []prompt.Finding
	for _, t := range templates {
		findings = append(findings, prompt.Lint(t)...)
	}
	if *jsonOut {
		if err := writeJSON(a.stdout, findings); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci prompt lint: %v\n", err)
			return 1
		}
	} else if len(findings) == 0 {
		fmt.Fprintf(a.stdout, "prompt lint: %d template(s) clean\n", len(templates))
	} else {
		for _, f := range findings {
			loc := f.Path
			if f.Line > 0 {
				loc = fmt.Sprintf("%s:%d", f.Path, f.Line)
			}
			fmt.Fprintf(a.stdout, "%s: %s [%s] %s\n", loc, f.Severity, f.Rule, f.Message)
		}
		fmt.Fprintf(a.stdout, "\n%d finding(s) across %d template(s)\n", len(findings), len(templates))
	}

	hasError := false
	hasWarn := false
	for _, f := range findings {
		if f.Severity == "error" {
			hasError = true
		}
		if f.Severity == "warn" {
			hasWarn = true
		}
	}
	if hasError || (*strict && hasWarn) {
		return 1
	}
	return 0
}

func (a *app) cmdReport(args []string) int {
	fs := newFlagSet("report", a.stderr)
	events := fs.String("events", "", "NDJSON events file from a run")
	eventsDir := fs.String("run-dir", "", "run artifact directory (uses events.ndjson inside)")
	jsonOut := fs.Bool("json", false, "print JSON")
	out := fs.String("out", "", "write output to this file")
	usageBefore := fs.String("usage-before", "", "usage snapshot before the run")
	usageAfter := fs.String("usage-after", "", "usage snapshot after the run")
	model := fs.String("model", "", "model label for the summary")
	failOnError := fs.Bool("fail-on-error", false, "exit 1 if the event stream contains errors")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	path := *events
	if path == "" && *eventsDir != "" {
		path = filepath.Join(*eventsDir, "events.ndjson")
	}
	if path == "" {
		fmt.Fprintln(a.stderr, "opencode-ci report: --events or --run-dir is required")
		return 2
	}
	summary, err := runner.ParseEvents(path)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci report: %v\n", err)
		return 1
	}
	var before, after *usage.Snapshot
	if *usageBefore != "" {
		before, err = usage.Load(*usageBefore)
		if err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci report: %v\n", err)
			return 1
		}
	}
	if *usageAfter != "" {
		after, err = usage.Load(*usageAfter)
		if err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci report: %v\n", err)
			return 1
		}
	}

	report := map[string]any{
		"events":     summary.Events,
		"eventTypes": summary.Types,
		"sessionId":  summary.SessionID,
		"cost":       summary.Cost,
		"tokens":     summary.Tokens,
		"errors":     summary.Errors,
	}
	if *model != "" {
		report["model"] = *model
	}
	if before != nil && after != nil {
		report["deltas"] = gate.Deltas(before, after)
	}

	var rendered string
	if *jsonOut {
		data, merr := json.MarshalIndent(report, "", "  ")
		if merr != nil {
			fmt.Fprintf(a.stderr, "opencode-ci report: %v\n", merr)
			return 1
		}
		rendered = string(data) + "\n"
	} else {
		var b strings.Builder
		fmt.Fprintf(&b, "## opencode-ci report\n\n")
		fmt.Fprintf(&b, "- Events: %d\n", summary.Events)
		if summary.SessionID != "" {
			fmt.Fprintf(&b, "- Session: `%s`\n", summary.SessionID)
		}
		if summary.Cost > 0 {
			fmt.Fprintf(&b, "- Cost: $%.4f\n", summary.Cost)
		}
		if len(summary.Tokens) > 0 {
			fmt.Fprintf(&b, "- Tokens: %v\n", summary.Tokens)
		}
		if len(summary.Errors) > 0 {
			fmt.Fprintf(&b, "- Errors:\n")
			for _, e := range summary.Errors {
				fmt.Fprintf(&b, "  - %s\n", e)
			}
		}
		if len(summary.Types) > 0 {
			fmt.Fprintf(&b, "\n| Event type | Count |\n|---|---:|\n")
			types := make([]string, 0, len(summary.Types))
			for t := range summary.Types {
				types = append(types, t)
			}
			sort.Strings(types)
			for _, t := range types {
				fmt.Fprintf(&b, "| %s | %d |\n", t, summary.Types[t])
			}
		}
		rendered = b.String()
	}

	if *out != "" {
		if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci report: %v\n", err)
			return 1
		}
		if err := os.WriteFile(*out, []byte(rendered), 0o644); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci report: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprint(a.stdout, rendered)
	}
	if *failOnError && len(summary.Errors) > 0 {
		return 1
	}
	return 0
}
