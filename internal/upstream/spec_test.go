package upstream

import (
	"strings"
	"testing"
)

func validLink() Link {
	return Link{
		Key:      "ccxt-funding-interval",
		Repo:     "Cairnstew-Projects/opencode-ci",
		Kind:     "bug",
		Severity: "major",
		Title:    "Funding interval treats daily as milliseconds",
		Summary:  "Daily intervals become 0.04h.",
		Evidence: []string{"src/x.py:961", "command: pytest -k funding"},
	}
}

func TestPolicyAllows(t *testing.T) {
	p := Policy{Owners: []string{"Cairnstew-Projects"}, Deny: []string{"Cairnstew-Projects/secret"}}
	cases := []struct {
		repo string
		want bool
	}{
		{"Cairnstew-Projects/tool", true},
		{"cairnstew-projects/tool", true}, // case-insensitive
		{"Cairnstew-Projects/secret", false},
		{"other/tool", false},
	}
	for _, c := range cases {
		if got := p.Allows(c.repo); got != c.want {
			t.Errorf("Allows(%q)=%v want %v", c.repo, got, c.want)
		}
	}
	if (Policy{Repos: []string{"o/r"}}).Allows("o/r2") {
		t.Error("exact repo must not prefix-match")
	}
	if !(Policy{Repos: []string{"o/*"}}).Allows("o/r") {
		t.Error("owner wildcard must match")
	}
	if (Policy{}).Allows("o/r") {
		t.Error("empty policy must allow nothing")
	}
}

func TestValidateFieldsRules(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Link)
		want   string
	}{
		{"key", func(l *Link) { l.Key = "Bad Key" }, "key"},
		{"repo", func(l *Link) { l.Repo = "nope" }, "repo"},
		{"kind", func(l *Link) { l.Kind = "chore" }, "kind"},
		{"severity", func(l *Link) { l.Severity = "huge" }, "severity"},
		{"title short", func(l *Link) { l.Title = "short" }, "title"},
		{"title newline", func(l *Link) { l.Title = "a long\ntitle here" }, "single line"},
		{"summary", func(l *Link) { l.Summary = "" }, "summary"},
		{"evidence empty", func(l *Link) { l.Evidence = nil }, "evidence"},
		{"evidence shape", func(l *Link) { l.Evidence = []string{"no anchor"} }, "path:line"},
		{"secret", func(l *Link) { l.Summary = "use ghp_abcdefghijklmnopqrstuvwx" }, "credential"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := validLink()
			c.mutate(&l)
			if err := l.validateFields(); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want error containing %q, got %v", c.want, err)
			}
		})
	}
	if err := validLink().validateFields(); err != nil {
		t.Fatalf("valid link rejected: %v", err)
	}
}

func TestSpecValidatePolicyAndDuplicates(t *testing.T) {
	l := validLink()
	s := Spec{Version: 1, Links: []Link{l, l}}
	p := Policy{Owners: []string{"Cairnstew-Projects"}}
	err := s.Validate(p)
	if err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("want duplicate error, got %v", err)
	}
	l2 := validLink()
	l2.Repo = "someone/else"
	s = Spec{Version: 1, Links: []Link{l2}}
	if err := s.Validate(p); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("want allowlist error, got %v", err)
	}
	if err := s.ValidateFields(); err != nil {
		t.Fatalf("structural validation must pass: %v", err)
	}
}

func TestParseSpecStrict(t *testing.T) {
	if _, err := ParseSpec([]byte(`{"version":1,"links":[],"extra":true}`)); err == nil {
		t.Fatal("unknown field must be rejected")
	}
	if _, err := ParseSpec([]byte(``)); err == nil {
		t.Fatal("empty spec must be rejected")
	}
	if _, err := ParseSpec([]byte(`{"version":1,"links":[]}`)); err != nil {
		t.Fatalf("valid shape rejected: %v", err)
	}
}

func TestStrictParsersRejectTrailingData(t *testing.T) {
	cases := []struct {
		name  string
		parse func() error
	}{
		{"spec", func() error {
			_, err := ParseSpec([]byte(`{"version":1,"links":[]} {}`))
			return err
		}},
		{"issue", func() error {
			_, err := ParseIssueChanged([]byte(`{"upstream":"o/u","issue":1,"action":"closed"} {}`))
			return err
		}},
		{"release", func() error {
			_, err := ParseReleaseEvent([]byte(`{"tag":"v1","url":"https://x"} {}`))
			return err
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := c.parse(); err == nil {
				t.Fatal("trailing JSON data must be rejected")
			}
		})
	}
}

func TestFingerprintStable(t *testing.T) {
	l := validLink()
	a := l.Fingerprint()
	l.Evidence = []string{"command: pytest -k funding", "src/x.py:961"}
	if l.Fingerprint() != a {
		t.Fatal("evidence order must not change the fingerprint")
	}
	l.Summary += " changed"
	if l.Fingerprint() == a {
		t.Fatal("summary change must change the fingerprint")
	}
}
