package gate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
)

func TestReadLedgerSkipsOversizedLineAndContinues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	valid1 := `{"date":"2026-12-10","window":"monthly","delta":2}`
	valid2 := `{"date":"2026-12-10","window":"monthly","delta":3}`
	huge := `{"date":"2026-12-10","window":"monthly","delta":` + strings.Repeat(" ", maxLedgerLine) + `4}`
	body := valid1 + "\n" + huge + "\n" + valid2 + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadLedger(path)
	if err != nil {
		t.Fatalf("oversized line must not abort the ledger: %v", err)
	}
	if len(entries) != 2 || entries[0].Delta != 2 || entries[1].Delta != 3 {
		t.Fatalf("unexpected entries: %+v", entries)
	}
}

func TestReadLedgerRejectsOversizedTotal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, safeio.MaxLedgerBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLedger(path); !errors.Is(err, safeio.ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
}
