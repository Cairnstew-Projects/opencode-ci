// Package slop implements a deterministic, model-free scan for common
// AI-slop patterns: hygiene debris, swallowed errors, type escape hatches,
// annotation noise, and unfinished success-path stubs.
//
// The scan is intentionally high precision: every finding names a file and a
// line a human can confirm, and nothing here calls a model or spends budget.
// Its Markdown output is the digest the `slop-review` and `deslop` prompts
// consume.
package slop

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
)

// MaxFileBytes bounds one scanned file. Larger files are skipped rather than
// truncated, so a finding always points at real text.
const MaxFileBytes = 512 * 1024

// Finding is one deterministic slop hit.
type Finding struct {
	Family  string `json:"family"`
	Rule    string `json:"rule"`
	Path    string `json:"path"`
	Line    int    `json:"line,omitempty"`
	Excerpt string `json:"excerpt,omitempty"`
	Message string `json:"message"`
}

// Result is the scan output. Truncated counts findings omitted by the caller's
// cap; it is set by the CLI, not by Scan.
type Result struct {
	Findings     []Finding `json:"findings"`
	FilesScanned int       `json:"filesScanned"`
	Truncated    int       `json:"truncated,omitempty"`
}

// Families reported by Scan.
const (
	FamilyHygiene         = "hygiene"
	FamilyErrorSwallowing = "error-swallowing"
	FamilyTypeLaxity      = "type-laxity"
	FamilyAnnotationNoise = "annotation-noise"
	FamilyIntegrity       = "integrity"
)

var skipDirs = map[string]bool{
	".git": true, ".hg": true, ".svn": true,
	"node_modules": true, "bower_components": true,
	"vendor": true, "third_party": true,
	".opencode-ci": true,
	"dist":         true, "build": true, "target": true,
	".venv": true, "venv": true, "__pycache__": true,
	".mypy_cache": true, ".pytest_cache": true, ".tox": true, ".ruff_cache": true,
	".next": true, ".nuxt": true, ".cache": true, ".gradle": true,
	".idea": true, ".vscode": true, "Pods": true,
}

var (
	reExceptHeader  = regexp.MustCompile(`^\s*except\b[^:]*:\s*$`)
	reExceptInline  = regexp.MustCompile(`^\s*except\b[^:]*:\s*(pass|continue|\.\.\.)\s*$`)
	reExceptPass    = regexp.MustCompile(`^\s*(pass|continue|\.\.\.)\s*$`)
	reBroadExcept   = regexp.MustCompile(`^\s*except\s*(?:Exception\b)?\s*(?:as\s+\w+\s*)?:`)
	reRubyRescue    = regexp.MustCompile(`^\s*rescue\b(?:\s+[\w:]+)?\s*$`)
	reRubyRescueEnd = regexp.MustCompile(`^\s*(end|nil)\s*$`)
	reEmptyCatch    = regexp.MustCompile(`\bcatch\s*(?:\([^)]*\))?\s*\{\s*\}`)
	reCatchHeader   = regexp.MustCompile(`\bcatch\s*(?:\([^)]*\))?\s*\{\s*$`)
	reGoIfErr       = regexp.MustCompile(`^\s*if\s+\w*[eE]rr\w*\s*!=\s*nil\s*\{\s*$`)
	reGoIfErrInline = regexp.MustCompile(`^\s*if\s+\w*[eE]rr\w*\s*!=\s*nil\s*\{\s*\}\s*$`)
	reJustClose     = regexp.MustCompile(`^\s*\}\s*$`)
	reDiscardError  = regexp.MustCompile(`(?i)^\s*(?:_|_,\s*_)\s*=\s*.*\berr(?:or)?\b.*$`)
	reAsUnknownAs   = regexp.MustCompile(`\bas unknown as\b`)
	reAsAny         = regexp.MustCompile(`\bas any\b`)
	reTSIgnore      = regexp.MustCompile(`//\s*@ts-(?:ignore|nocheck)\b`)
	reTypeIgnore    = regexp.MustCompile(`#\s*type:\s*ignore\b`)
	reDebugOutput   = regexp.MustCompile(`\bconsole\.(log|debug)\s*\(|\bdebugger\s*;|\bSystem\.out\.println\s*\(|\bvar_dump\s*\(|\bdbg!\s*\(|\bbreakpoint\s*\(\s*\)|\bbinding\.pry\b|\bbyebug\b|\bprint\(\s*["']DEBUG`)
	// Comments use //, #, or -- depending on the language.
	reCommentedStmt = regexp.MustCompile(`^\s*(?://|#|--)\s*(?:return\b|if\b|for\b|while\b|func\b|def\b|import\b|const\b|var\b|let\b|class\b)`)
	reCommentedCall = regexp.MustCompile(`^\s*(?://|#|--)\s*[A-Za-z_][\w.]*\([^)]*\)\s*;?\s*$`)
	reUnfinished    = regexp.MustCompile(`(?i)\b(todo|fixme|hack|xxx)\b`)
	reReturnValue   = regexp.MustCompile(`^\s*return(\s+(true|True|1|nil|None))?\s*$`)
	reJustPass      = regexp.MustCompile(`^\s*pass\s*$`)
	reShebang       = regexp.MustCompile(`(?i)^#!.*\b(sh|bash|zsh|ksh|dash|fish|python[0-9.]*|node|deno|bun|ruby|perl|php|lua|awk|tclsh|pwsh|powershell)\b`)
)

var scratchNames = map[string]string{
	"plan.md":    "committed plan file",
	"scratch.md": "committed scratch file",
}

// Scan walks root (a directory or a single file) and returns deterministic
// findings sorted by path, line, and rule.
func Scan(root string) (Result, error) {
	info, err := os.Stat(root)
	if err != nil {
		return Result{}, err
	}
	res := Result{Findings: []Finding{}}
	add := func(path string, findings []Finding) {
		res.Findings = append(res.Findings, findings...)
	}
	scanOne := func(path, rel string) error {
		st, serr := os.Stat(path)
		if serr != nil {
			return serr
		}
		if !st.Mode().IsRegular() || st.Size() > MaxFileBytes {
			return nil
		}
		findings, scanned, ferr := scanFile(path, rel)
		if ferr != nil {
			return ferr
		}
		if scanned {
			res.FilesScanned++
			add(path, findings)
		}
		return nil
	}

	if !info.IsDir() {
		if err := scanOne(root, filepath.ToSlash(filepath.Clean(root))); err != nil {
			return Result{}, err
		}
		sortFindings(res.Findings)
		return res, nil
	}

	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			if path != root && skipDirs[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			rel = path
		}
		return scanOne(path, filepath.ToSlash(rel))
	})
	if walkErr != nil {
		return Result{}, walkErr
	}
	sortFindings(res.Findings)
	return res, nil
}

func scanFile(path, rel string) ([]Finding, bool, error) {
	var findings []Finding
	if msg, ok := scratchFinding(rel); ok {
		findings = append(findings, Finding{
			Family:  FamilyHygiene,
			Rule:    "scratch-file",
			Path:    rel,
			Message: msg,
		})
	}
	data, err := safeio.ReadFile(path, MaxFileBytes)
	if err != nil {
		if errors.Is(err, safeio.ErrTooLarge) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if strings.IndexByte(string(data), 0) >= 0 {
		return findings, false, nil
	}
	// Content rules run on source files only. Documentation and prompt text
	// legitimately name these patterns and would otherwise be all false
	// positives; scratch-file detection above still applies everywhere.
	if !isSource(rel, data) {
		return findings, true, nil
	}
	lines := strings.Split(string(data), "\n")
	for i, raw := range lines {
		lineNo := i + 1
		line := strings.TrimRight(raw, "\r")
		addLine := func(family, rule, msg string) {
			findings = append(findings, Finding{
				Family:  family,
				Rule:    rule,
				Path:    rel,
				Line:    lineNo,
				Excerpt: excerpt(line),
				Message: msg,
			})
		}

		// Error swallowing: empty handlers and discarded error values.
		switch {
		case reExceptInline.MatchString(line):
			addLine(FamilyErrorSwallowing, "swallowed-error", "empty exception handler")
		case reExceptHeader.MatchString(line):
			if j := nextNonEmpty(lines, i); j >= 0 && reExceptPass.MatchString(lines[j]) {
				addLine(FamilyErrorSwallowing, "swallowed-error", "exception handler only passes")
			} else if reBroadExcept.MatchString(line) {
				addLine(FamilyErrorSwallowing, "broad-except", "bare or broad exception handler")
			}
		case reBroadExcept.MatchString(line):
			addLine(FamilyErrorSwallowing, "broad-except", "bare or broad exception handler")
		}
		if reEmptyCatch.MatchString(line) {
			addLine(FamilyErrorSwallowing, "swallowed-error", "empty catch block")
		} else if reCatchHeader.MatchString(line) {
			if j := nextNonEmpty(lines, i); j >= 0 && reJustClose.MatchString(lines[j]) {
				addLine(FamilyErrorSwallowing, "swallowed-error", "empty catch block")
			}
		}
		if reGoIfErrInline.MatchString(line) {
			addLine(FamilyErrorSwallowing, "swallowed-error", "empty error branch")
		} else if reGoIfErr.MatchString(line) {
			if j := nextNonEmpty(lines, i); j >= 0 && reJustClose.MatchString(lines[j]) {
				addLine(FamilyErrorSwallowing, "swallowed-error", "empty error branch")
			}
		}
		if reRubyRescue.MatchString(line) {
			if j := nextNonEmpty(lines, i); j >= 0 && reRubyRescueEnd.MatchString(lines[j]) {
				addLine(FamilyErrorSwallowing, "swallowed-error", "empty rescue clause")
			}
		}
		if reDiscardError.MatchString(line) {
			addLine(FamilyErrorSwallowing, "discarded-error", "error value discarded into a blank identifier")
		}

		// Type escape hatches.
		switch {
		case reAsUnknownAs.MatchString(line):
			addLine(FamilyTypeLaxity, "type-escape-hatch", "double cast past the type checker")
		case reAsAny.MatchString(line):
			addLine(FamilyTypeLaxity, "type-escape-hatch", "cast to any")
		case reTSIgnore.MatchString(line):
			addLine(FamilyTypeLaxity, "suppressed-type-error", "@ts-ignore suppresses a type error")
		case reTypeIgnore.MatchString(line):
			addLine(FamilyTypeLaxity, "suppressed-type-error", "type: ignore suppresses a type error")
		}

		// Hygiene: debug output and commented-out code.
		if reDebugOutput.MatchString(line) {
			addLine(FamilyHygiene, "debug-output", "debug output left in source")
		}
		if reCommentedStmt.MatchString(line) || reCommentedCall.MatchString(line) {
			addLine(FamilyAnnotationNoise, "commented-out-code", "commented-out code")
		}

		// Integrity: an unfinished marker next to a success return or a bare
		// pass. That shape reports done while doing nothing.
		if reUnfinished.MatchString(line) {
			for k := i + 1; k < len(lines) && k <= i+2; k++ {
				if strings.TrimSpace(lines[k]) == "" {
					continue
				}
				if reReturnValue.MatchString(lines[k]) || reJustPass.MatchString(lines[k]) {
					addLine(FamilyIntegrity, "unfinished-stub", "unfinished marker beside a success return or pass")
				}
				break
			}
		}
	}
	return findings, true, nil
}

// sourceExts lists source extensions worth applying content rules to. It
// covers common languages and script families rather than one stack; unknown
// extensions fall back to shebang detection so extensionless scripts work.
var sourceExts = map[string]bool{
	".go": true, ".py": true, ".js": true, ".jsx": true, ".ts": true, ".tsx": true,
	".mjs": true, ".cjs": true, ".rs": true, ".java": true, ".kt": true, ".kts": true,
	".scala": true, ".groovy": true, ".gradle": true, ".cs": true, ".fs": true, ".fsx": true,
	".vb": true, ".rb": true, ".php": true, ".pl": true, ".pm": true, ".lua": true,
	".c": true, ".h": true, ".cc": true, ".cpp": true, ".cxx": true, ".hpp": true, ".hh": true,
	".m": true, ".mm": true, ".swift": true, ".dart": true,
	".ex": true, ".exs": true, ".erl": true, ".hrl": true, ".clj": true, ".cljs": true, ".cljc": true,
	".hs": true, ".ml": true, ".mli": true, ".elm": true, ".purs": true,
	".r": true, ".jl": true, ".zig": true, ".nim": true, ".cr": true, ".sol": true,
	".sh": true, ".bash": true, ".zsh": true, ".ksh": true, ".fish": true, ".ps1": true,
	".bat": true, ".cmd": true, ".vbs": true, ".awk": true, ".tcl": true,
	".sql": true, ".vue": true, ".svelte": true, ".astro": true,
	".nix": true, ".tf": true, ".hcl": true, ".proto": true,
}

func isSource(rel string, data []byte) bool {
	if sourceExts[strings.ToLower(filepath.Ext(rel))] {
		return true
	}
	if filepath.Ext(rel) == "" {
		first := data
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			first = data[:i]
		}
		return reShebang.Match(first)
	}
	return false
}

func scratchFinding(rel string) (string, bool) {
	base := strings.ToLower(filepath.Base(rel))
	if msg, ok := scratchNames[base]; ok {
		return msg, true
	}
	for _, suffix := range []string{".tmp", ".bak", ".orig", ".rej"} {
		if strings.HasSuffix(base, suffix) {
			return "committed temporary or backup file", true
		}
	}
	if strings.HasSuffix(base, "~") {
		return "committed editor backup file", true
	}
	return "", false
}

func nextNonEmpty(lines []string, i int) int {
	for k := i + 1; k < len(lines) && k <= i+2; k++ {
		if strings.TrimSpace(lines[k]) != "" {
			return k
		}
	}
	return -1
}

func excerpt(line string) string {
	s := strings.TrimSpace(line)
	if len(s) > 120 {
		s = s[:117] + "..."
	}
	return s
}

func sortFindings(findings []Finding) {
	sort.SliceStable(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Rule < b.Rule
	})
}

// Markdown renders the digest consumed by the slop prompt templates.
func Markdown(res Result) string {
	var b strings.Builder
	b.WriteString("# slop scan\n\n")
	b.WriteString("Deterministic scan; no model was called.\n\n")
	if len(res.Findings) == 0 {
		fmt.Fprintf(&b, "No findings across %d scanned file(s).\n", res.FilesScanned)
		return b.String()
	}
	counts := map[string]int{}
	var order []string
	for _, f := range res.Findings {
		if _, ok := counts[f.Family]; !ok {
			order = append(order, f.Family)
		}
		counts[f.Family]++
	}
	sort.Strings(order)
	fmt.Fprintf(&b, "%d finding(s) across %d scanned file(s).\n", len(res.Findings), res.FilesScanned)
	if res.Truncated > 0 {
		fmt.Fprintf(&b, " %d finding(s) were omitted by the cap.\n", res.Truncated)
	}
	b.WriteString("\n| Family | Count |\n|---|---:|\n")
	for _, fam := range order {
		fmt.Fprintf(&b, "| %s | %d |\n", fam, counts[fam])
	}
	for _, fam := range order {
		fmt.Fprintf(&b, "\n## %s\n\n", fam)
		for _, f := range res.Findings {
			if f.Family != fam {
				continue
			}
			loc := f.Path
			if f.Line > 0 {
				loc = fmt.Sprintf("%s:%d", f.Path, f.Line)
			}
			fmt.Fprintf(&b, "- `%s` — %s (`%s`)", loc, f.Message, f.Rule)
			if f.Excerpt != "" {
				fmt.Fprintf(&b, "\n  `%s`", strings.ReplaceAll(f.Excerpt, "`", "'"))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}
