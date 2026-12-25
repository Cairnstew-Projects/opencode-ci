package gate

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
)

// maxLedgerLine bounds per-entry memory. A longer line is corrupt and skipped
// like an unparseable entry, without stopping the rest of the ledger.
const maxLedgerLine = 1 << 20

// LedgerEntry records the monthly percentage points a single run consumed.
type LedgerEntry struct {
	TS     time.Time `json:"ts"`
	Date   string    `json:"date"`
	Window string    `json:"window"`
	Delta  float64   `json:"delta"`
	RunID  string    `json:"runId,omitempty"`
	Model  string    `json:"model,omitempty"`
}

// ReadLedger reads a JSONL ledger. A missing file is an empty ledger.
func ReadLedger(path string) ([]LedgerEntry, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("gate: read ledger: %w", err)
	}
	defer f.Close()

	var out []LedgerEntry
	lr := &io.LimitedReader{R: f, N: safeio.MaxLedgerBytes + 1}
	r := bufio.NewReader(lr)
	var line []byte
	oversize := false
	for {
		chunk, isPrefix, rerr := r.ReadLine()
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return nil, fmt.Errorf("gate: scan ledger: %w", rerr)
		}
		if !oversize {
			if len(line)+len(chunk) > maxLedgerLine {
				oversize = true
				line = nil
			} else {
				line = append(line, chunk...)
			}
		}
		if !isPrefix {
			if !oversize {
				appendLedgerEntry(line, &out)
			}
			line = line[:0]
			oversize = false
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
	}
	if lr.N == 0 {
		return nil, fmt.Errorf("gate: read ledger: %w", safeio.ErrTooLarge)
	}
	return out, nil
}

func appendLedgerEntry(raw []byte, out *[]LedgerEntry) {
	line := strings.TrimSpace(string(raw))
	if line == "" {
		return
	}
	var e LedgerEntry
	if err := json.Unmarshal([]byte(line), &e); err != nil {
		// A corrupt line must not disable the gate.
		return
	}
	if e.Date == "" && !e.TS.IsZero() {
		e.Date = e.TS.UTC().Format("2006-01-02")
	}
	*out = append(*out, e)
}

// AppendLedger appends entries to a JSONL ledger, creating parent directories.
func AppendLedger(path string, entries ...LedgerEntry) error {
	if path == "" || len(entries) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("gate: create ledger dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("gate: open ledger: %w", err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, e := range entries {
		if e.Date == "" {
			ts := e.TS
			if ts.IsZero() {
				ts = time.Now().UTC()
			}
			e.Date = ts.UTC().Format("2006-01-02")
		}
		if err := enc.Encode(e); err != nil {
			return fmt.Errorf("gate: encode ledger entry: %w", err)
		}
	}
	return nil
}
