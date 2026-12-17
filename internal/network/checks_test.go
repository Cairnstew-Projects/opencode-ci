package network

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func available(tools ...string) LookPath {
	return func(name string) (string, error) {
		for _, t := range tools {
			if t == name {
				return "/usr/bin/" + name, nil
			}
		}
		return "", os.ErrNotExist
	}
}

func touch(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDetect(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		tools []string
		want  []string
	}{
		{
			name:  "go project",
			files: map[string]string{"go.mod": "module x\n"},
			tools: []string{"go"},
			want:  []string{"go build ./...", "go test ./..."},
		},
		{
			name:  "go project without the toolchain is not a check",
			files: map[string]string{"go.mod": "module x\n"},
			want:  nil,
		},
		{
			name:  "uv project",
			files: map[string]string{"pyproject.toml": "[project]\n", "uv.lock": ""},
			tools: []string{"uv"},
			want:  []string{"uv run --locked python -m pytest -q"},
		},
		{
			name:  "python project without a lockfile falls back to python3",
			files: map[string]string{"pyproject.toml": "[project]\n"},
			tools: []string{"python3"},
			want:  []string{"python3 -m pytest -q"},
		},
		{
			name:  "npm script",
			files: map[string]string{"package.json": `{"scripts":{"test":"vitest"}}`},
			tools: []string{"npm"},
			want:  []string{"npm test --silent"},
		},
		{
			name:  "package.json without a test script",
			files: map[string]string{"package.json": `{"scripts":{"build":"tsc"}}`},
			tools: []string{"npm"},
			want:  nil,
		},
		{
			name:  "nix flake",
			files: map[string]string{"flake.nix": "{}\n"},
			tools: []string{"nix"},
			want:  []string{"nix flake check --no-build"},
		},
		{
			name:  "empty repository",
			files: map[string]string{"README.md": "# x\n"},
			tools: []string{"go", "uv", "npm", "nix", "python3"},
			want:  nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range tc.files {
				touch(t, dir, name, body)
			}
			got := Detect(dir, available(tc.tools...))
			if len(got) != len(tc.want) {
				t.Fatalf("Detect = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("Detect = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestResolveChecksPrefersConfigured(t *testing.T) {
	dir := t.TempDir()
	touch(t, dir, "go.mod", "module x\n")
	j := Job{WorkDir: dir, Checks: []string{"make lint"}}

	checks, mode := ResolveChecks(j)
	if mode != CheckConfigured {
		t.Fatalf("mode = %s", mode)
	}
	if len(checks) != 1 || checks[0] != "make lint" {
		t.Fatalf("checks = %v", checks)
	}
}

func TestLimitedBufferKeepsBoundedTail(t *testing.T) {
	var b limitedBuffer
	chunk := []byte(strings.Repeat("x", 1024))
	total := 0
	for i := 0; i < (maxCommandOutput/len(chunk))+4; i++ {
		n, err := b.Write(chunk)
		if err != nil || n != len(chunk) {
			t.Fatalf("Write = %d, %v", n, err)
		}
		total += n
	}
	got := b.String()
	if total <= maxCommandOutput {
		t.Fatalf("test did not exceed the limit: wrote %d", total)
	}
	if len(got) != maxCommandOutput {
		t.Fatalf("buffer kept %d bytes, want %d", len(got), maxCommandOutput)
	}
	if n, err := b.Write([]byte("TAIL")); err != nil || n != 4 {
		t.Fatalf("Write TAIL = %d, %v", n, err)
	}
	if !strings.HasSuffix(b.String(), "TAIL") {
		t.Fatal("buffer did not keep the most recent output")
	}
}

func TestRunChecksStopsAtFirstFailure(t *testing.T) {
	dir := t.TempDir()
	results := RunChecks(context.Background(), dir, []string{"true", "false", "true"}, nil)
	if len(results) != 2 {
		t.Fatalf("expected the run to stop after the failure, got %d results", len(results))
	}
	if !results[0].Passed || results[1].Passed {
		t.Fatalf("results = %+v", results)
	}
	if failed := Failure(results); failed == nil || failed.Command != "false" {
		t.Fatalf("Failure = %+v", failed)
	}
	if msg := FailedCommands(results); msg == "" {
		t.Fatal("FailedCommands returned nothing")
	}
}
