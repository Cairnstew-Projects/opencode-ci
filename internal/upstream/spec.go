// Package upstream validates model-authored upstream issue reports and files
// them in owner-controlled repositories. The model never performs a GitHub
// write: every action is validated, deduplicated, and redacted here.
package upstream

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
)

// Spec is the model-authored artifact.
type Spec struct {
	Version int    `json:"version"`
	Links   []Link `json:"links"`
}

// Link is one candidate upstream defect.
type Link struct {
	Key          string   `json:"key"`
	Repo         string   `json:"repo"`
	Kind         string   `json:"kind"`
	Severity     string   `json:"severity"`
	Title        string   `json:"title"`
	Summary      string   `json:"summary"`
	Evidence     []string `json:"evidence"`
	SuggestedFix string   `json:"suggested_fix,omitempty"`
	Sensitive    bool     `json:"sensitive,omitempty"`
}

// Source identifies the issue whose run produced the report.
type Source struct {
	Repo  string
	Issue int
}

func (s Source) String() string {
	return fmt.Sprintf("%s#%d", s.Repo, s.Issue)
}

// Policy is the deterministic write gate.
type Policy struct {
	Owners   []string
	Repos    []string
	Deny     []string
	MaxLinks int
}

var (
	ownerRE    = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	repoRE     = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	keyRE      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{2,64}$`)
	evidenceRE = regexp.MustCompile(`^(command:|\S+:\d)`)
	secretREs  = []*regexp.Regexp{
		regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`),
		regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),
		regexp.MustCompile(`sk-[A-Za-z0-9_-]{20,}`),
		regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
		regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{10,}`),
		regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
		regexp.MustCompile(`(?i)api[_-]?key[^a-z0-9]{0,4}[:=][^a-z0-9]{0,4}[A-Za-z0-9]{16,}`),
	}
	allowedKinds    = map[string]bool{"bug": true, "feature": true, "docs": true, "perf": true, "test": true}
	allowedSeverity = map[string]bool{"blocker": true, "major": true, "minor": true, "nit": true}
)

// Allows reports whether repo may be written to. Deny always wins; an empty
// policy allows nothing.
func (p Policy) Allows(repo string) bool {
	repo = strings.ToLower(strings.TrimSpace(repo))
	for _, pat := range p.Deny {
		if matches(pat, repo) {
			return false
		}
	}
	for _, pat := range p.Repos {
		if matches(pat, repo) {
			return true
		}
	}
	for _, pat := range p.Owners {
		if matches(pat, repo) {
			return true
		}
	}
	return false
}

// matches accepts a bare owner ("Cairnstew"), a repository ("Cairnstew/tool"),
// or an owner wildcard ("Cairnstew/*").
func matches(pattern, repo string) bool {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	repo = strings.ToLower(strings.TrimSpace(repo))
	if pattern == "" {
		return false
	}
	if !strings.Contains(pattern, "/") {
		owner, _, _ := strings.Cut(repo, "/")
		return pattern == owner
	}
	if strings.HasSuffix(pattern, "/*") {
		return strings.HasPrefix(repo, strings.TrimSuffix(pattern, "*"))
	}
	return pattern == repo
}

// ParseSpec decodes and structurally validates the artifact.
func ParseSpec(data []byte) (Spec, error) {
	var s Spec
	if len(bytes.TrimSpace(data)) == 0 {
		return s, errors.New("upstream: spec is empty")
	}
	if err := decodeStrictJSON(data, &s); err != nil {
		return s, fmt.Errorf("upstream: parse spec: %w", err)
	}
	return s, nil
}

// decodeStrictJSON decodes exactly one JSON object, rejecting unknown fields
// and any trailing tokens.
func decodeStrictJSON(data []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing data after JSON object")
		}
		return err
	}
	return nil
}

// ValidateFields applies every structural rule; the write policy is not
// applied because out-of-policy links are still recorded as proposals.
func (s Spec) ValidateFields() error { return s.validate(nil) }

// Validate applies every field rule and the write policy.
func (s Spec) Validate(p Policy) error { return s.validate(&p) }

func (s Spec) validate(p *Policy) error {
	if s.Version != 1 {
		return fmt.Errorf("upstream: version must be 1, got %d", s.Version)
	}
	max := 5
	if p != nil && p.MaxLinks > 0 {
		max = p.MaxLinks
	}
	if len(s.Links) == 0 {
		return errors.New("upstream: links must not be empty")
	}
	if len(s.Links) > max {
		return fmt.Errorf("upstream: %d links exceeds max %d", len(s.Links), max)
	}
	seen := map[string]bool{}
	var errs []error
	for i, l := range s.Links {
		prefix := fmt.Sprintf("links[%d]", i)
		if l.Key != "" {
			prefix = fmt.Sprintf("links[%q]", l.Key)
		}
		if err := l.validate(p); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", prefix, err))
			continue
		}
		if seen[l.Key] {
			errs = append(errs, fmt.Errorf("%s: duplicate key", prefix))
		}
		seen[l.Key] = true
	}
	return errors.Join(errs...)
}

func (l Link) validate(p *Policy) error {
	if !keyRE.MatchString(l.Key) {
		return errors.New("key must match ^[a-z0-9][a-z0-9-]{2,64}$")
	}
	if !repoRE.MatchString(l.Repo) {
		return errors.New("repo must be owner/name")
	}
	if p != nil && !p.Allows(l.Repo) {
		return fmt.Errorf("repo %q is outside the upstream allowlist", l.Repo)
	}
	if !allowedKinds[l.Kind] {
		return errors.New("kind must be bug|feature|docs|perf|test")
	}
	if !allowedSeverity[l.Severity] {
		return errors.New("severity must be blocker|major|minor|nit")
	}
	if n := len(strings.TrimSpace(l.Title)); n < 8 || n > 120 {
		return errors.New("title must be 8..120 characters")
	}
	if strings.ContainsAny(l.Title, "\r\n") {
		return errors.New("title must be a single line")
	}
	if n := len(l.Summary); n < 1 || n > 8000 {
		return errors.New("summary must be 1..8000 bytes")
	}
	if len(l.Evidence) == 0 || len(l.Evidence) > 10 {
		return errors.New("evidence must have 1..10 entries")
	}
	for i, e := range l.Evidence {
		if len(e) > 500 {
			return fmt.Errorf("evidence[%d] exceeds 500 bytes", i)
		}
		if !evidenceRE.MatchString(strings.TrimSpace(e)) {
			return fmt.Errorf("evidence[%d] must be path:line or command", i)
		}
	}
	if len(l.SuggestedFix) > 8000 {
		return errors.New("suggested_fix exceeds 8000 bytes")
	}
	for _, re := range secretREs {
		if re.MatchString(l.text()) {
			return errors.New("content matches a credential pattern")
		}
	}
	return nil
}

// validateFields applies structural rules only; policy is checked by
// Spec.Validate for write candidates and by File for the proposal path.
func (l Link) validateFields() error {
	return l.validate(nil)
}

func (l Link) text() string {
	return strings.Join([]string{l.Title, l.Summary, l.SuggestedFix, strings.Join(l.Evidence, "\n")}, "\n")
}

// Fingerprint changes when the substance of a report changes, so an existing
// open issue is updated only when the evidence materially changed.
func (l Link) Fingerprint() string {
	evidence := append([]string(nil), l.Evidence...)
	for i := range evidence {
		evidence[i] = strings.TrimSpace(evidence[i])
	}
	sort.Strings(evidence)
	parts := []string{
		l.Key, strings.ToLower(l.Repo), l.Kind,
		normalizeTitle(l.Title),
		strings.Join(strings.Fields(l.Summary), " "),
		strings.Join(evidence, "\n"),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func normalizeTitle(s string) string {
	fields := strings.Fields(strings.ToLower(s))
	for i, f := range fields {
		var b strings.Builder
		for _, r := range f {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
				b.WriteRune(r)
			}
		}
		fields[i] = b.String()
	}
	return strings.Join(fields, " ")
}
