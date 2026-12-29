package chain

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
)

// DecisionLog is one JSONL record appended after a resolution.
type DecisionLog struct {
	TS       int64  `json:"ts"`
	Agent    string `json:"agent"`
	Chosen   string `json:"chosen"`
	Skipped  []Skip `json:"skipped"`
	Degraded bool   `json:"degraded"`
	Blocked  bool   `json:"blocked,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// AppendDecisionLog writes one decision line, trimming the file in batches to
// keep it bounded. Logging is best-effort — it never fails a run.
func AppendDecisionLog(path, agent string, d Decision) {
	if path == "" {
		return
	}
	rec := DecisionLog{
		TS:       time.Now().Unix(),
		Agent:    agent,
		Chosen:   d.Model,
		Skipped:  d.Skipped,
		Degraded: d.Degraded,
		Blocked:  d.Blocked,
		Reason:   d.Reason,
	}
	if rec.Skipped == nil {
		rec.Skipped = []Skip{}
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(path); err != nil {
				return
			}
		} else if !st.Mode().IsRegular() {
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()

	// Trim in batches only when far over the cap.
	if st, err := os.Stat(path); err == nil && st.Size() > 4<<20 {
		trimTail(path, 2000)
	}
}

// maxDecisionLogTailBytes bounds how much of the decision log trimTail reads.
// The log is trimmed by keeping its newest lines, so reading from the end is
// both sufficient and safe even if the file grew far past the trim threshold.
const maxDecisionLogTailBytes = 4 << 20

func trimTail(path string, keep int) {
	data, truncated, err := readTail(path, maxDecisionLogTailBytes)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) <= keep && !truncated {
		return
	}
	if keep <= 0 {
		keep = 1
	}
	if len(lines) > keep {
		lines = lines[len(lines)-keep:]
	}
	out := strings.Join(lines, "\n") + "\n"
	_ = safeio.WriteFileAtomic(path, []byte(out), 0o755, 0o644)
}

// readTail reads at most maxBytes from the end of path. When the file is
// larger than maxBytes, the partial first line is discarded so callers only
// see complete records.
func readTail(path string, maxBytes int64) ([]byte, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	offset := int64(0)
	if st.Size() > maxBytes {
		offset = st.Size() - maxBytes
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, false, err
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, false, err
	}
	if offset > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			return nil, true, nil
		}
		return data[i+1:], true, nil
	}
	return data, false, nil
}
