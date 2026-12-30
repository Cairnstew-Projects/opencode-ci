package runner

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

// Bounds on the in-memory summary of an event stream. The raw NDJSON is always
// kept on disk; these caps stop a runaway model response or error loop from
// exhausting the CLI's memory.
const (
	MaxEventResponseBytes  = 4 << 20
	MaxEventErrors         = 100
	MaxEventErrorBytes     = 256 << 10
	MaxEventErrorMessage   = 4 << 10
	responseTruncatedLabel = "\n… [truncated]"
)

// EventSummary is the best-effort extraction from an NDJSON event stream.
type EventSummary struct {
	Events    int
	Types     map[string]int
	SessionID string
	Cost      float64
	Tokens    map[string]float64
	Errors    []string
	Text      string
}

// ParseEvents scans an NDJSON file produced by `opencode run --format json`.
// The event schema is not contractual, so every lookup is optional and the raw
// file is always preserved.
func ParseEvents(path string) (EventSummary, error) {
	s := EventSummary{Types: map[string]int{}, Tokens: map[string]float64{}}
	f, err := os.Open(path)
	if err != nil {
		return s, err
	}
	defer f.Close()
	return ParseEventsReader(f)
}

// ParseEventsReader parses an event stream from r. It is the streaming entry
// point for callers that already hold the bytes (for example a run artifact).
func ParseEventsReader(r io.Reader) (EventSummary, error) {
	s := EventSummary{Types: map[string]int{}, Tokens: map[string]float64{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	textBytes := 0
	textTruncated := false
	errorBytes := 0
	omittedErrors := 0
	addError := func(msg string) {
		if msg == "" {
			return
		}
		msg = truncateEventText(msg, MaxEventErrorMessage)
		if len(s.Errors) >= MaxEventErrors || errorBytes+len(msg) > MaxEventErrorBytes {
			omittedErrors++
			return
		}
		s.Errors = append(s.Errors, msg)
		errorBytes += len(msg)
	}
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			continue
		}
		s.Events++
		if typ, ok := obj["type"].(string); ok && typ != "" {
			s.Types[typ]++
			if strings.Contains(strings.ToLower(typ), "error") {
				if msg := stringField(obj, "message", "error"); msg != "" {
					addError(msg)
				} else {
					addError(typ)
				}
			}
		}
		if s.SessionID == "" {
			s.SessionID = stringField(obj, "sessionID", "sessionId", "session_id")
		}
		if role, _ := obj["role"].(string); !strings.EqualFold(role, "user") {
			if text := extractText(obj); text != "" && !textTruncated {
				sep := ""
				if s.Text != "" && !strings.HasSuffix(s.Text, "\n") {
					sep = "\n"
				}
				addition := sep + text
				if textBytes+len(addition) > MaxEventResponseBytes {
					remaining := MaxEventResponseBytes - textBytes - len(sep)
					if remaining > 0 {
						s.Text += sep + truncateEventText(text, remaining)
					}
					s.Text += responseTruncatedLabel
					textBytes = MaxEventResponseBytes
					textTruncated = true
				} else {
					s.Text += addition
					textBytes += len(addition)
				}
			}
		}
		if v, ok := numberField(obj, "cost"); ok {
			s.Cost += v
		}
		if tokens, ok := obj["tokens"].(map[string]any); ok {
			addTokens(s.Tokens, "", tokens)
		}
		// `opencode run --format json` carries cost and token usage on the
		// `part` object of step-finish events, not at the top level of the
		// event. Accept both shapes; the schema is not contractual.
		if part, ok := obj["part"].(map[string]any); ok {
			if v, ok := numberField(part, "cost"); ok {
				s.Cost += v
			}
			if tokens, ok := part["tokens"].(map[string]any); ok {
				addTokens(s.Tokens, "", tokens)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return s, err
	}
	if omittedErrors > 0 {
		s.Errors = append(s.Errors, fmt.Sprintf("... (%d more error events omitted)", omittedErrors))
	}
	return s, nil
}

// addTokens accumulates numeric token fields, flattening nested maps (for
// example cache.read) with a dot-separated key so the result stays
// map[string]float64.
func addTokens(dst map[string]float64, prefix string, tokens map[string]any) {
	for k, v := range tokens {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		if nested, ok := v.(map[string]any); ok {
			addTokens(dst, key, nested)
			continue
		}
		if f, ok := toFloat(v); ok {
			dst[key] += f
		}
	}
}

func truncateEventText(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// extractText pulls assistant-visible text out of the common event shapes. The
// schema is not contractual, so this is intentionally permissive; the raw
// NDJSON is always preserved for exact recovery.
func extractText(obj map[string]any) string {
	if v, ok := obj["text"].(string); ok && v != "" {
		return v
	}
	if part, ok := obj["part"].(map[string]any); ok {
		if v, ok := part["text"].(string); ok && v != "" {
			return v
		}
	}
	if v, ok := obj["content"].(string); ok && v != "" {
		return v
	}
	return ""
}

func stringField(obj map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := obj[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func numberField(obj map[string]any, key string) (float64, bool) {
	if v, ok := obj[key]; ok {
		return toFloat(v)
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}
