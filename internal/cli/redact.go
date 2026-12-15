package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/logx"
)

// redactArtifacts replaces registered secrets in every file under dir.
//
// The credential is intentionally not part of the prompt, but an agent or
// tool can echo environment values into the event stream. Scrubbing before the
// artifact step means the key cannot leak through an uploaded artifact even if
// something upstream prints it.
func redactArtifacts(dir string, secrets []string, log *logx.Logger) {
	if dir == "" {
		return
	}
	clean := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if len(s) >= 4 {
			clean = append(clean, s)
		}
	}
	if len(clean) == 0 {
		return
	}

	scrubbed := 0
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		// Only regular files are artifacts we own. Following a symlink could
		// rewrite a file outside the run directory, and reading a FIFO or
		// device could block or fail in surprising ways.
		if !info.Mode().IsRegular() {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		out := string(data)
		changed := false
		for _, secret := range clean {
			if strings.Contains(out, secret) {
				out = strings.ReplaceAll(out, secret, "[REDACTED]")
				changed = true
			}
		}
		if !changed {
			return nil
		}
		if werr := os.WriteFile(path, []byte(out), info.Mode().Perm()); werr == nil {
			scrubbed++
		}
		return nil
	})
	if scrubbed > 0 && log != nil {
		log.Warn("redacted credential material from artifacts", "files", scrubbed)
	}
}
