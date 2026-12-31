package failures

import (
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

func TestDigestRendersWindowGroupsAndJobs(t *testing.T) {
	now := time.Date(2026, 12, 14, 5, 0, 0, 0, time.UTC)
	g := testGroup("ci", "main", 10, 11)
	digest := Digest([]Failure{g}, DigestOptions{
		Since:     now.Add(-24 * time.Hour),
		Now:       now,
		Truncated: true,
		Details: map[int64][]github.WorkflowJob{
			11: {{
				Name:       "test",
				Conclusion: "failure",
				Steps: []github.WorkflowStep{
					{Name: "checkout", Conclusion: "success"},
					{Name: "go test", Conclusion: "failure"},
				},
			}},
		},
		MaxDetails: 5,
	})
	for _, want := range []string{
		"## Failed workflow runs",
		"`2026-12-13T05:00:00Z` to `2026-12-14T05:00:00Z` (24h)",
		"older runs may be missing",
		"**1** failing workflow group(s), **2** failed run(s)",
		"### `ci` (push on main, 2 failed run(s))",
		"Failed jobs: `test` (`go test`)",
	} {
		if !strings.Contains(digest, want) {
			t.Fatalf("digest missing %q:\n%s", want, digest)
		}
	}
}

func TestDigestEmptyWindow(t *testing.T) {
	digest := Digest(nil, DigestOptions{
		Since: time.Date(2026, 12, 13, 5, 0, 0, 0, time.UTC),
		Now:   time.Date(2026, 12, 14, 5, 0, 0, 0, time.UTC),
	})
	if !strings.Contains(digest, "No failed workflow runs in the window.") {
		t.Fatalf("unexpected digest: %s", digest)
	}
}

func TestFailedJobsLineIgnoresPassingJobs(t *testing.T) {
	line := failedJobsLine([]github.WorkflowJob{
		{Name: "ok", Conclusion: "success"},
		{Name: "lint", Conclusion: "failure", Steps: []github.WorkflowStep{{Name: "golangci-lint", Conclusion: "failure"}}},
	})
	if line != "`lint` (`golangci-lint`)" {
		t.Fatalf("unexpected line: %q", line)
	}
}

func TestFailedJobsLineEscapesMarkdownAndNewlines(t *testing.T) {
	line := failedJobsLine([]github.WorkflowJob{{
		Name: "lint`\n## injected", Conclusion: "failure",
		Steps: []github.WorkflowStep{{Name: "step`\r\nx", Conclusion: "failure"}},
	}})
	if strings.ContainsAny(line, "\r\n") {
		t.Fatalf("line break survived escaping: %q", line)
	}
	if line != "`lint' ## injected` (`step'  x`)" {
		t.Fatalf("unexpected escaped line: %q", line)
	}
}
