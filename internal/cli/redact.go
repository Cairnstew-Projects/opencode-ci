package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/logx"
)

// cleanSecrets drops values too short to be meaningful credentials and sorts
// longest-first so a secret containing another is fully replaced.
func cleanSecrets(secrets []string) []string {
	clean := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if len(s) >= 4 {
			clean = append(clean, s)
		}
	}
	sort.Slice(clean, func(i, j int) bool { return len(clean[i]) > len(clean[j]) })
	return clean
}

func redactText(s string, secrets []string) string {
	for _, secret := range secrets {
		if len(secret) >= 4 {
			s = strings.ReplaceAll(s, secret, "[REDACTED]")
		}
	}
	return s
}

func redactMap(values map[string]string, secrets []string) map[string]string {
	out := make(map[string]string, len(values))
	for k, v := range values {
		out[k] = redactText(v, secrets)
	}
	return out
}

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
	clean := cleanSecrets(secrets)
	if len(clean) == 0 {
		return
	}

	scrubbed := 0
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if log != nil {
				log.Warn("could not scan artifacts for redaction", "path", path, "error", err.Error())
			}
			return nil
		}
		if d.IsDir() {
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
		out := redactText(string(data), clean)
		if out == string(data) {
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
