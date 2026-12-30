package runner

import (
	"os"
	"path/filepath"
	"testing"
)

// opencode emits step-finish cost/tokens on the `part` object. Missing this
// shape left run.json without cost or tokens for every real run.
func TestParseEventsPartCostAndTokens(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.ndjson")
	body := `{"type":"step_finish","part":{"type":"step-finish","cost":0.5,"tokens":{"input":100,"output":20,"reasoning":5,"cache":{"read":40,"write":0}}}}
{"type":"step_finish","part":{"type":"step-finish","cost":0.25,"tokens":{"input":10,"output":4,"cache":{"read":6,"write":2}}}}
{"type":"session","sessionID":"ses_1"}
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := ParseEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Cost != 0.75 {
		t.Fatalf("cost = %v, want 0.75", s.Cost)
	}
	want := map[string]float64{
		"input": 110, "output": 24, "reasoning": 5,
		"cache.read": 46, "cache.write": 2,
	}
	for k, v := range want {
		if s.Tokens[k] != v {
			t.Fatalf("tokens[%s] = %v, want %v (%+v)", k, s.Tokens[k], v, s.Tokens)
		}
	}
}
