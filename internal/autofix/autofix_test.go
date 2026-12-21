package autofix

import (
	"testing"
	"time"
)

func TestFingerprintStableAndDistinguishesJobs(t *testing.T) {
	a := Fingerprint(".github/workflows/ci.yml", []string{"test", "lint"})
	b := Fingerprint(".github/workflows/ci.yml", []string{"lint", "test"})
	if a != b {
		t.Fatalf("job order must not change fingerprint: %s != %s", a, b)
	}
	c := Fingerprint(".github/workflows/ci.yml", []string{"build"})
	if a == c {
		t.Fatalf("different failing jobs must fingerprint differently: %s", a)
	}
}

func TestIssueFingerprintPrefersMarkerThenFailureKeyThenIssue(t *testing.T) {
	body := "intro\n" + FingerprintMarker("abcdef") + "\n<!-- opencode-ci:ci-failure key=deadbeef latest=1 -->"
	if got := IssueFingerprint(body, 4); got != "abcdef" {
		t.Fatalf("want explicit marker, got %q", got)
	}
	if got := IssueFingerprint("<!-- opencode-ci:ci-failure key=deadbeef latest=1 -->", 4); got != "failure-deadbeef" {
		t.Fatalf("want failure key fallback, got %q", got)
	}
	if got := IssueFingerprint("plain human issue", 4); got != "issue-4" {
		t.Fatalf("want issue fallback, got %q", got)
	}
}

func TestCheckAttemptCapSetssNeedsHuman(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	st := NewState()
	RecordAttempt(&st, "fp1", 1, now.Add(-2*time.Hour))
	RecordAttempt(&st, "fp1", 1, now.Add(-time.Hour))
	d := Check(st, DefaultPolicy(), "fp1", now, false, false)
	if d.Allowed || !d.NeedsHuman || d.Attempts != 2 {
		t.Fatalf("cap should block and request needs-human: %+v", d)
	}
	if d2 := Check(st, DefaultPolicy(), "fp1", now, true, false); !d2.Allowed || !d2.Override {
		t.Fatalf("explicit trigger should override attempt cap: %+v", d2)
	}
	pol := DefaultPolicy()
	pol.SkipAttemptCap = true
	if d3 := Check(st, pol, "fp1", now, false, false); !d3.Allowed {
		t.Fatalf("SkipAttemptCap should allow flow runs: %+v", d3)
	}
}

func TestCheckDailyCapTripsBreaker(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	pol := DefaultPolicy()
	st := NewState()
	for i := 0; i < pol.MaxPerDay-1; i++ {
		RecordAttempt(&st, "fp"+string(rune('a'+i%26)), i+1, now.Add(-time.Duration(i+1)*time.Minute))
	}
	if d := Check(st, pol, "new-fp", now, false, false); !d.Allowed || d.BreakerTripped {
		t.Fatalf("below daily cap should allow: %+v", d)
	}
	RecordAttempt(&st, "last-fp", 99, now.Add(-time.Minute))
	d := Check(st, pol, "new-fp", now, false, false)
	if d.Allowed || !d.BreakerTripped {
		t.Fatalf("daily cap should trip breaker: %+v", d)
	}
	if d := Check(st, pol, "new-fp", now, false, true); !d.Allowed {
		t.Fatalf("force should bypass breaker: %+v", d)
	}
}

func TestCheckRedMergeStreakTripsBreaker(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	st := NewState()
	RecordMerge(&st, "fp", 1, "sha1", "red", now.Add(-3*time.Hour))
	RecordMerge(&st, "fp", 1, "sha2", "red", now.Add(-2*time.Hour))
	if d := Check(st, DefaultPolicy(), "new-fp", now, false, false); d.BreakerTripped {
		t.Fatalf("two red merges should not trip yet: %+v", d)
	}
	RecordMerge(&st, "fp", 1, "sha3", "red", now.Add(-time.Hour))
	if d := Check(st, DefaultPolicy(), "new-fp", now, false, false); !d.BreakerTripped {
		t.Fatalf("three consecutive red merges should trip: %+v", d)
	}
	RecordMerge(&st, "fp", 1, "sha4", "green", now.Add(-30*time.Minute))
	if d := Check(st, DefaultPolicy(), "new-fp", now, false, false); d.BreakerTripped {
		t.Fatalf("green merge should break the red streak: %+v", d)
	}
}

func TestRecordMergeUpdatesLatestAttempt(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	st := NewState()
	RecordAttempt(&st, "fp", 7, now.Add(-time.Hour))
	RecordMerge(&st, "fp", 7, "sha", "green", now)
	attempts := st.Fingerprints["fp"].Attempts
	if len(attempts) != 1 || attempts[0].Outcome != "merged" || attempts[0].SHA != "sha" || attempts[0].CI != "green" {
		t.Fatalf("attempt not updated: %+v", attempts)
	}
}
