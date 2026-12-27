package cli

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/logx"
)

func redactMap(values map[string]string, secrets []string) map[string]string {
	out := make(map[string]string, len(values))
	for k, v := range values {
		out[k] = logx.RedactText(v, secrets)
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
	clean := logx.CleanSecrets(secrets)
	if len(clean) == 0 {
		return
	}

	warn := func(msg, path string, err error) {
		if log != nil {
			log.Warn(msg, "path", path, "error", err.Error())
		}
	}
	scrubbed := 0
	walkErr := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			warn("could not scan artifacts for redaction", path, err)
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			warn("could not stat artifact for redaction", path, ierr)
			return nil
		}
		// Only regular files are artifacts we own. Following a symlink could
		// rewrite a file outside the run directory, and reading a FIFO or
		// device could block or fail in surprising ways.
		if !info.Mode().IsRegular() {
			return nil
		}
		changed, rerr := redactFile(path, info.Mode().Perm(), clean)
		if rerr != nil {
			warn("could not redact artifact", path, rerr)
			return nil
		}
		if changed {
			scrubbed++
		}
		return nil
	})
	if walkErr != nil {
		warn("could not scan artifacts for redaction", dir, walkErr)
	}
	if scrubbed > 0 && log != nil {
		log.Warn("redacted credential material from artifacts", "files", scrubbed)
	}
}

// redactFile streams one artifact through a temporary file so a large event
// stream is never loaded into memory. It returns whether any secret matched.
func redactFile(path string, perm fs.FileMode, secrets []string) (bool, error) {
	src, err := os.Open(path)
	if err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".redact-*")
	if err != nil {
		_ = src.Close()
		return false, err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	changed, rerr := redactStream(src, tmp, secrets)
	cerr := src.Close()
	if rerr != nil {
		cleanup()
		return false, rerr
	}
	if cerr != nil {
		cleanup()
		return false, cerr
	}
	if !changed {
		cleanup()
		return false, nil
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return false, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return false, err
	}
	return true, nil
}

// redactStream copies r to w, replacing every secret longest-first. Bytes that
// could be the prefix of a secret spanning a read boundary are retained until
// the next chunk arrives, so replacements stay correct with bounded memory.
func redactStream(r io.Reader, w io.Writer, secrets []string) (bool, error) {
	if len(secrets) == 0 {
		_, err := io.Copy(w, r)
		return false, err
	}
	maxLen := 0
	for _, s := range secrets {
		if len(s) > maxLen {
			maxLen = len(s)
		}
	}
	buf := make([]byte, 32*1024)
	pending := ""
	changed := false
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			pending += string(buf[:n])
			for idx, match := earliestSecret(pending, secrets); idx >= 0; idx, match = earliestSecret(pending, secrets) {
				if idx > 0 {
					if _, err := io.WriteString(w, pending[:idx]); err != nil {
						return changed, err
					}
				}
				if _, err := io.WriteString(w, "[REDACTED]"); err != nil {
					return changed, err
				}
				changed = true
				pending = pending[idx+len(match):]
			}
			keep := maxLen - 1
			if len(pending) > keep {
				cut := len(pending) - keep
				if _, err := io.WriteString(w, pending[:cut]); err != nil {
					return changed, err
				}
				pending = pending[cut:]
			}
		}
		if rerr == io.EOF {
			if pending != "" {
				if _, err := io.WriteString(w, pending); err != nil {
					return changed, err
				}
			}
			return changed, nil
		}
		if rerr != nil {
			return changed, rerr
		}
	}
}

func earliestSecret(s string, secrets []string) (int, string) {
	best := -1
	match := ""
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if i := strings.Index(s, secret); i >= 0 {
			if best < 0 || i < best || (i == best && len(secret) > len(match)) {
				best = i
				match = secret
			}
		}
	}
	return best, match
}
