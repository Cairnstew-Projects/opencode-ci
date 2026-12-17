package runner

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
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

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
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
					s.Errors = append(s.Errors, msg)
				} else {
					s.Errors = append(s.Errors, typ)
				}
			}
		}
		if s.SessionID == "" {
			s.SessionID = stringField(obj, "sessionID", "sessionId", "session_id")
		}
		if role, _ := obj["role"].(string); !strings.EqualFold(role, "user") {
			if text := extractText(obj); text != "" {
				if s.Text != "" && !strings.HasSuffix(s.Text, "\n") {
					s.Text += "\n"
				}
				s.Text += text
			}
		}
		if v, ok := numberField(obj, "cost"); ok {
			s.Cost += v
		}
		if tokens, ok := obj["tokens"].(map[string]any); ok {
			for k, v := range tokens {
				if f, ok := toFloat(v); ok {
					s.Tokens[k] += f
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return s, err
	}
	return s, nil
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
