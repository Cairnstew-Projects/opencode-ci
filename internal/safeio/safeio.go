// Package safeio bounds local file reads so oversized or untrusted
// artifacts cannot exhaust memory.
package safeio

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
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
