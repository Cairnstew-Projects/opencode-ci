// Package safeio bounds local file reads so oversized or untrusted
// artifacts cannot exhaust memory.
package safeio

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
)

// Size limits for local inputs. They are deliberately generous for real
// files while still bounding memory against a corrupt or hostile artifact.
const (
	MaxConfigBytes = 1 << 20
	MaxPromptBytes = 1 << 20
	MaxStateBytes  = 1 << 20
	MaxResultBytes = 4 << 20
	MaxLedgerBytes = 8 << 20
	MaxKeyBytes    = 64 << 10
)

// ErrTooLarge reports that a file exceeded its configured limit.
var ErrTooLarge = errors.New("file exceeds size limit")

// ReadUpTo reads at most max+1 bytes (or everything when max <= 0). The extra
// byte lets truncation-aware callers detect that the source was larger.
func ReadUpTo(r io.Reader, max int64) ([]byte, error) {
	if max <= 0 || max == math.MaxInt64 {
		return io.ReadAll(r)
	}
	return io.ReadAll(io.LimitReader(r, max+1))
}

// ReadFileUpTo opens path and reads at most max+1 bytes.
func ReadFileUpTo(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ReadUpTo(f, max)
}

// ReadFile reads path, returning ErrTooLarge when it contains more than max
// bytes. Callers that need to truncate instead of rejecting should use
// ReadFileUpTo.
func ReadFile(path string, max int64) ([]byte, error) {
	if max <= 0 {
		return nil, errors.New("safeio: limit must be positive")
	}
	data, err := ReadFileUpTo(path, max)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%w (%d bytes max)", ErrTooLarge, max)
	}
	return data, nil
}

// WriteFileAtomic writes data through a unique temporary file in the target
// directory and renames it into place. Renaming replaces an existing symlink
// instead of following it, so a pre-planted link cannot redirect the write.
func WriteFileAtomic(path string, data []byte, dirMode, fileMode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = tmp.Close()
		}
		_ = os.Remove(tmpName)
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Chmod(fileMode); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	closed = true
	return os.Rename(tmpName, path)
}
