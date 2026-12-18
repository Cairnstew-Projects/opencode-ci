package network

import (
	"os/exec"
	"sync"
)

// maxCommandOutput bounds how much of a subprocess's combined output is kept in
// memory. Git errors and check results are displayed truncated anyway, so a
// verbose check or repository cannot allocate without limit.
const maxCommandOutput = 256 * 1024

type limitedBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if n >= maxCommandOutput {
		b.buf = append(b.buf[:0], p[n-maxCommandOutput:]...)
		return n, nil
	}
	if drop := len(b.buf) + n - maxCommandOutput; drop > 0 {
		b.buf = b.buf[drop:]
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// runCombined runs cmd with stdout and stderr captured into one bounded tail
// buffer, keeping the same contract as CombinedOutput for callers that only
// need the trailing output and the exit error.
func runCombined(cmd *exec.Cmd) (string, error) {
	out := &limitedBuffer{}
	cmd.Stdout = out
	cmd.Stderr = out
	err := cmd.Run()
	return out.String(), err
}
