package slop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSlopFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func rulesOf(findings []Finding) map[string]bool {
	out := map[string]bool{}
	for _, f := range findings {
		out[f.Rule] = true
	}
	return out
}

func TestScanFindsDeterministicFamilies(t *testing.T) {
	root := t.TempDir()
	writeSlopFile(t, root, "src/app.py", strings.Join([]string{
		"def load(path):",
		"    try:",
		"        return open(path).read()",
		"    except Exception:",
		"        pass",
		"",
		"# return old_value",
		"print(\"DEBUG\", 1)",
		"value = data as unknown as User",
	}, "\n"))
	writeSlopFile(t, root, "src/empty.js", "try { run() } catch (e) {}\n")
	writeSlopFile(t, root, "src/stub.py", "def enforce():\n    # TODO: integrate\n    return True\n")
	writeSlopFile(t, root, "PLAN.md", "# scratch plan\n")

	res, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	rules := rulesOf(res.Findings)
	for _, want := range []string{
		"swallowed-error",
		"commented-out-code",
		"debug-output",
		"type-escape-hatch",
		"unfinished-stub",
		"scratch-file",
	} {
		if !rules[want] {
			t.Errorf("missing rule %q in %+v", want, res.Findings)
		}
	}
	if res.FilesScanned != 4 {
		t.Errorf("FilesScanned = %d, want 4", res.FilesScanned)
	}
}

func TestScanAcrossLanguageFamilies(t *testing.T) {
	root := t.TempDir()
	writeSlopFile(t, root, "lib/task.rb", strings.Join([]string{
		"def run",
		"  begin",
		"    work",
		"  rescue",
		"  end",
		"  binding.pry",
		"  # return old_value",
		"end",
	}, "\n"))
	writeSlopFile(t, root, "bin/deploy", "#!/usr/bin/env bash\n# return 0\necho ok\n")
	writeSlopFile(t, root, "module.nix", "{ }: {\n  # if true\n  x = 1;\n}\n")
	writeSlopFile(t, root, "src/Main.java", "class Main {\n  void f() { System.out.println(\"x\"); }\n}\n")
	writeSlopFile(t, root, "src/ok.py", "_ = compute()\n")
	writeSlopFile(t, root, "src/main.go", "package p\n\nfunc f() error {\n\tif err != nil {\n\t}\n\treturn nil\n}\n")

	res, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	rules := rulesOf(res.Findings)
	for _, want := range []string{"swallowed-error", "debug-output", "commented-out-code"} {
		if !rules[want] {
			t.Errorf("missing rule %q in %+v", want, res.Findings)
		}
	}
	byPath := map[string][]Finding{}
	for _, f := range res.Findings {
		byPath[f.Path] = append(byPath[f.Path], f)
	}
	for _, path := range []string{"bin/deploy", "module.nix", "src/Main.java", "src/main.go", "lib/task.rb"} {
		if len(byPath[path]) == 0 {
			t.Errorf("expected findings in %s: %+v", path, res.Findings)
		}
	}
	if len(byPath["src/ok.py"]) != 0 {
		t.Errorf("idiomatic blank assignment flagged: %+v", byPath["src/ok.py"])
	}
}

func TestScanIgnoresCleanCodeAndSkippedDirs(t *testing.T) {
	root := t.TempDir()
	writeSlopFile(t, root, "src/clean.py", "def add(a, b):\n    return a + b\n")
	writeSlopFile(t, root, "node_modules/pkg/index.js", "console.log('not ours')\n")
	writeSlopFile(t, root, "src/pic.bin", "a\x00b as unknown as X")
	writeSlopFile(t, root, "docs/guide.md", "Use `as unknown as` only as a last resort.\n")

	res, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 0 {
		t.Fatalf("expected no findings, got %+v", res.Findings)
	}
	if res.FilesScanned != 2 {
		t.Fatalf("FilesScanned = %d, want 2 (docs counted, binary skipped)", res.FilesScanned)
	}
}

func TestScanEmptyCatchForms(t *testing.T) {
	root := t.TempDir()
	writeSlopFile(t, root, "src/inline.js", "try { run() } catch (e) {}\n")
	writeSlopFile(t, root, "src/multiline.js", "try {\n  run()\n} catch (e) {\n}\n")

	res, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range res.Findings {
		if f.Rule == "swallowed-error" {
			got[f.Path] = true
		}
	}
	for _, path := range []string{"src/inline.js", "src/multiline.js"} {
		if !got[path] {
			t.Errorf("missing swallowed-error for %s in %+v", path, res.Findings)
		}
	}
}

func TestScanSingleFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "one.go")
	writeSlopFile(t, root, "one.go", "package p\n\nfunc f() error {\n\t_ = err\n\treturn nil\n}\n")
	res, err := Scan(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 1 || res.Findings[0].Rule != "discarded-error" {
		t.Fatalf("unexpected findings: %+v", res.Findings)
	}
	if res.Findings[0].Path != filepath.ToSlash(filepath.Clean(path)) {
		t.Fatalf("path = %q", res.Findings[0].Path)
	}
}

func TestMarkdownDigest(t *testing.T) {
	res := Result{
		FilesScanned: 3,
		Findings: []Finding{{
			Family:  FamilyErrorSwallowing,
			Rule:    "swallowed-error",
			Path:    "src/a.py",
			Line:    4,
			Excerpt: "    pass",
			Message: "empty exception handler",
		}},
	}
	out := Markdown(res)
	for _, want := range []string{
		"# slop scan",
		"no model was called",
		"| error-swallowing | 1 |",
		"`src/a.py:4`",
		"`swallowed-error`",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("markdown missing %q:\n%s", want, out)
		}
	}
	empty := Markdown(Result{FilesScanned: 2})
	if !strings.Contains(empty, "No findings across 2 scanned file(s).") {
		t.Errorf("unexpected empty digest:\n%s", empty)
	}
}

func TestScanSkipsSymlinksAndOversizedFiles(t *testing.T) {
	root := t.TempDir()
	writeSlopFile(t, root, "src/clean.py", "def add(a, b):\n    return a + b\n")
	writeSlopFile(t, root, "src/oversized.py", strings.Repeat("x", MaxFileBytes+1))

	outside := filepath.Join(t.TempDir(), "outside.py")
	if err := os.WriteFile(outside, []byte("print(\"DEBUG\", 1)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "src", "link.py")); err != nil {
		t.Logf("symlinks unavailable: %v", err)
	}

	res, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if res.FilesScanned != 1 {
		t.Fatalf("FilesScanned = %d, want 1 (only the regular in-bound file)", res.FilesScanned)
	}
	if len(res.Findings) != 0 {
		t.Fatalf("symlink or oversized file produced findings: %+v", res.Findings)
	}
}
