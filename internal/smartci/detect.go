package smartci

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
)

// MaxFiles bounds the detection walk. A repository beyond this count is still
// scanned for the manifests already seen; the cap only keeps memory bounded.
const MaxFiles = 20000

// MaxManifestBytes bounds a manifest read (package.json, pyproject.toml, ...).
const MaxManifestBytes = 512 * 1024

var skipDirs = map[string]bool{
	".git": true, ".hg": true, ".svn": true,
	"node_modules": true, "bower_components": true,
	"vendor": true, "third_party": true,
	".opencode-ci": true,
	"dist":         true, "build": true, "target": true,
	".venv": true, "venv": true, "__pycache__": true,
	".mypy_cache": true, ".pytest_cache": true, ".tox": true, ".ruff_cache": true,
	".next": true, ".nuxt": true, ".cache": true, ".gradle": true,
	".terraform": true, ".idea": true, ".vscode": true, "Pods": true,
	// Local tool state and scaffolding templates are not the project's own
	// runnable infrastructure.
	".opencode": true, ".direnv": true, ".devenv": true, "templates": true,
}

// Facts is the lightweight project inventory detection produces. All paths
// are relative to Root and slash-separated.
type Facts struct {
	Root   string
	Files  []string
	exts   map[string]int
	exact  map[string]bool
	byBase map[string][]string
}

// Detect walks root and collects the files and extension counts probes use.
func Detect(root string) (*Facts, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("smartci: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("smartci: %s is not a directory", root)
	}
	f := &Facts{
		Root:   root,
		exts:   map[string]int{},
		exact:  map[string]bool{},
		byBase: map[string][]string{},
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
		if len(f.Files) >= MaxFiles {
			return fs.SkipAll
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			rel = path
		}
		rel = filepath.ToSlash(rel)
		f.add(rel)
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("smartci: walk %s: %w", root, walkErr)
	}
	f.finish()
	return f, nil
}

func (f *Facts) add(rel string) {
	f.Files = append(f.Files, rel)
	f.exact[rel] = true
	base := filepath.Base(rel)
	f.byBase[base] = append(f.byBase[base], rel)
	if ext := strings.ToLower(filepath.Ext(rel)); ext != "" {
		f.exts[ext]++
	}
}

func (f *Facts) finish() {
	sort.Strings(f.Files)
	sortPaths(f.byBase)
}

func sortPaths(m map[string][]string) {
	for _, list := range m {
		sort.Slice(list, func(i, j int) bool {
			di, dj := strings.Count(list[i], "/"), strings.Count(list[j], "/")
			if di != dj {
				return di < dj
			}
			return list[i] < list[j]
		})
	}
}

// Has reports whether an exact relative path exists.
func (f *Facts) Has(rel string) bool {
	return f.exact[filepath.ToSlash(rel)]
}

// FindBase returns the files with the given base name, shallowest first.
func (f *Facts) FindBase(name string) []string {
	out := append([]string(nil), f.byBase[name]...)
	sort.Slice(out, func(i, j int) bool {
		di, dj := strings.Count(out[i], "/"), strings.Count(out[j], "/")
		if di != dj {
			return di < dj
		}
		return out[i] < out[j]
	})
	return out
}

// FirstBase returns the shallowest matching file, or "".
func (f *Facts) FirstBase(name string) string {
	paths := f.FindBase(name)
	if len(paths) == 0 {
		return ""
	}
	return paths[0]
}

// FindMatching returns rel paths accepted by pred, in lexical order.
func (f *Facts) FindMatching(pred func(rel string) bool) []string {
	var out []string
	for _, rel := range f.Files {
		if pred(rel) {
			out = append(out, rel)
		}
	}
	return out
}

// FindExt returns files with the given extension (lowercase, with dot).
func (f *Facts) FindExt(ext string) []string {
	ext = strings.ToLower(ext)
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	return f.FindMatching(func(rel string) bool {
		return strings.ToLower(filepath.Ext(rel)) == ext
	})
}

// CountExt reports how many files have the extension.
func (f *Facts) CountExt(ext string) int {
	ext = strings.ToLower(ext)
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	return f.exts[ext]
}

// HasDir reports whether any tracked file lives under rel/.
func (f *Facts) HasDir(rel string) bool {
	prefix := strings.TrimSuffix(filepath.ToSlash(rel), "/") + "/"
	for _, p := range f.Files {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// Read returns a bounded manifest file's bytes, relative to Root.
func (f *Facts) Read(rel string) ([]byte, bool) {
	path := filepath.Join(f.Root, filepath.FromSlash(rel))
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > MaxManifestBytes {
		return nil, false
	}
	data, err := safeio.ReadFile(path, MaxManifestBytes)
	if err != nil {
		return nil, false
	}
	return data, true
}

// FirstNonEmpty returns the first matching base path from the candidates, in
// priority order.
func (f *Facts) FirstNonEmpty(names ...string) string {
	for _, name := range names {
		if p := f.FirstBase(name); p != "" {
			return p
		}
	}
	return ""
}

// DirOf returns the relative directory of a path ("" for the root).
func DirOf(rel string) string {
	dir := filepath.ToSlash(filepath.Dir(rel))
	if dir == "." {
		return ""
	}
	return dir
}

func limitEvidence(paths []string, limit int) []string {
	if len(paths) > limit {
		return append([]string(nil), paths[:limit]...)
	}
	return append([]string(nil), paths...)
}

// stackDef is the detection metadata for one stack.
type stackDef struct {
	ID     string
	Title  string
	Detect func(f *Facts) []string
}

func allStacks() []stackDef {
	return []stackDef{
		{ID: StackPython, Title: "Python", Detect: detectPython},
		{ID: StackNix, Title: "Nix", Detect: detectNix},
		{ID: StackGo, Title: "Go", Detect: detectGo},
		{ID: StackNode, Title: "Node / JavaScript", Detect: detectNode},
		{ID: StackRust, Title: "Rust", Detect: detectRust},
		{ID: StackShell, Title: "Shell", Detect: detectShell},
		{ID: StackTerraform, Title: "Terraform", Detect: detectTerraform},
		{ID: StackDocker, Title: "Docker", Detect: detectDocker},
		{ID: StackGitHubActions, Title: "GitHub Actions", Detect: detectGitHubActions},
	}
}

// DetectStacks returns the stacks evidenced by the facts, in stable order.
func DetectStacks(f *Facts) []Stack {
	var out []Stack
	for _, def := range allStacks() {
		ev := def.Detect(f)
		if len(ev) == 0 {
			continue
		}
		out = append(out, Stack{ID: def.ID, Title: def.Title, Evidence: ev})
	}
	return out
}

// StackIDs returns all known stack ids in stable order.
func StackIDs() []string {
	defs := allStacks()
	out := make([]string, 0, len(defs))
	for _, d := range defs {
		out = append(out, d.ID)
	}
	return out
}

// OutputKey returns the GITHUB_OUTPUT key for a stack boolean. Keys are
// namespaced so smartci can share a job with the other action commands.
func OutputKey(stack string) string {
	return "smartci_has_" + strings.ReplaceAll(stack, "-", "_")
}
