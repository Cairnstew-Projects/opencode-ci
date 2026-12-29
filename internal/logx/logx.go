// Package logx is a tiny structured logger for opencode-ci.
//
// Design goals:
//   - Logs go to stderr; stdout is reserved for machine-readable results.
//   - Secrets never reach the log: every string value is passed through the
//     registered redaction list, and values are additionally redacted when the
//     attribute key looks secret-ish.
//   - JSON mode is one object per line so CI can ship logs to any collector.
package logx

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// Level is a log severity.
type Level int

const (
	Debug Level = iota
	Info
	Warn
	Error
)

func (l Level) String() string {
	switch l {
	case Debug:
		return "debug"
	case Warn:
		return "warn"
	case Error:
		return "error"
	default:
		return "info"
	}
}

func parseLevel(s string) Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return Debug
	case "warn", "warning":
		return Warn
	case "error", "fatal":
		return Error
	default:
		return Info
	}
}

// Options configures a Logger.
type Options struct {
	Out     io.Writer
	Level   Level
	JSON    bool
	Secrets []string
}

// Logger writes structured, redacted log lines.
type Logger struct {
	mu      sync.Mutex
	out     io.Writer
	level   Level
	json    bool
	secrets []string
}

// New returns a Logger. The level defaults to OPENCODE_CI_LOG_LEVEL or info,
// and JSON output is enabled when OPENCODE_CI_LOG_FORMAT=json.
func New(opts Options) *Logger {
	if opts.Out == nil {
		opts.Out = os.Stderr
	}
	if opts.Level == 0 {
		opts.Level = parseLevel(os.Getenv("OPENCODE_CI_LOG_LEVEL"))
	}
	if !opts.JSON {
		opts.JSON = strings.EqualFold(os.Getenv("OPENCODE_CI_LOG_FORMAT"), "json")
	}
	return &Logger{out: opts.Out, level: opts.Level, json: opts.JSON, secrets: CleanSecrets(opts.Secrets)}
}

// CleanSecrets drops values too short to be meaningful credentials, removes
// duplicates, and sorts longest-first so a secret containing another is fully
// replaced.
func CleanSecrets(secrets []string) []string {
	clean := make([]string, 0, len(secrets))
	seen := make(map[string]bool, len(secrets))
	for _, s := range secrets {
		if len(strings.TrimSpace(s)) < 4 || seen[s] {
			continue
		}
		seen[s] = true
		clean = append(clean, s)
	}
	sort.Slice(clean, func(i, j int) bool { return len(clean[i]) > len(clean[j]) })
	return clean
}

// RedactText returns s with every secret replaced by [REDACTED].
func RedactText(s string, secrets []string) string {
	return redactTextSorted(s, CleanSecrets(secrets))
}

func redactTextSorted(s string, secrets []string) string {
	for _, secret := range secrets {
		if len(secret) >= 4 {
			s = strings.ReplaceAll(s, secret, "[REDACTED]")
		}
	}
	return s
}

// AddSecret registers an additional value to redact.
func (l *Logger) AddSecret(s string) {
	if len(strings.TrimSpace(s)) < 4 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.secrets = CleanSecrets(append(l.secrets, s))
}

// SetLevel changes the minimum level.
func (l *Logger) SetLevel(level Level) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.level = level
}

// Redact returns s with every registered secret replaced.
func (l *Logger) Redact(s string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.redactLocked(s)
}

func (l *Logger) redactLocked(s string) string {
	return redactTextSorted(s, l.secrets)
}

// Debug logs at debug level.
func (l *Logger) Debug(msg string, kv ...any) { l.log(Debug, msg, kv...) }

// Info logs at info level.
func (l *Logger) Info(msg string, kv ...any) { l.log(Info, msg, kv...) }

// Warn logs at warn level.
func (l *Logger) Warn(msg string, kv ...any) { l.log(Warn, msg, kv...) }

// Error logs at error level.
func (l *Logger) Error(msg string, kv ...any) { l.log(Error, msg, kv...) }

func (l *Logger) log(level Level, msg string, kv ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if level < l.level {
		return
	}
	msg = l.redactLocked(msg)
	fields := l.fieldsLocked(kv)
	now := time.Now().UTC().Format(time.RFC3339)

	if l.json {
		obj := map[string]any{
			"ts":    now,
			"level": level.String(),
			"msg":   msg,
		}
		for k, v := range fields {
			obj[k] = v
		}
		enc := json.NewEncoder(l.out)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(obj)
		return
	}

	var b strings.Builder
	b.WriteString(now)
	b.WriteByte(' ')
	b.WriteString(strings.ToUpper(level.String()))
	b.WriteByte(' ')
	b.WriteString(oneLine(msg))
	if len(fields) > 0 {
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, " %s=%s", oneLine(k), oneLine(fmt.Sprint(fields[k])))
		}
	}
	b.WriteByte('\n')
	_, _ = io.WriteString(l.out, b.String())
}

// oneLine keeps an untrusted message or field from forging extra log records
// in the line-oriented text format. JSON mode escapes newlines already.
func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", `\r`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}

func (l *Logger) fieldsLocked(kv []any) map[string]any {
	fields := make(map[string]any, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		key, ok := kv[i].(string)
		if !ok {
			key = fmt.Sprint(kv[i])
		}
		val := kv[i+1]
		switch v := val.(type) {
		case string:
			val = l.redactLocked(v)
		case error:
			if v != nil {
				val = l.redactLocked(v.Error())
			}
		}
		if looksSecret(key) {
			val = "[REDACTED]"
		}
		fields[key] = val
	}
	return fields
}

func looksSecret(key string) bool {
	k := strings.ToLower(key)
	for _, needle := range []string{"secret", "token", "password", "apikey", "api_key", "authorization", "credential"} {
		if strings.Contains(k, needle) {
			return true
		}
	}
	return false
}
