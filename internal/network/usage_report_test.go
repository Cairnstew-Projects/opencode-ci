package network

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func usageJSON(rolling, weekly, monthly float64) string {
	return fmt.Sprintf(`{"usage":{
  "rolling":{"percent":%v,"status":"ok","resetsAt":"2026-12-24T14:00:00Z"},
  "weekly":{"percent":%v,"status":"ok","resetsAt":"2026-12-28T00:00:00Z"},
  "monthly":{"percent":%v,"status":"ok","resetsAt":"2027-01-20T00:00:00Z"}
}}`, rolling, weekly, monthly)
}

func artifact(id int64, name string, created time.Time) github.Artifact {
	a := github.Artifact{ID: id, Name: name, SizeInBytes: 1000, CreatedAt: created}
	a.WorkflowRun.ID = id * 10
	return a
}

type fakeArtifactAPI struct {
	artifacts   map[string][]github.Artifact
	zips        map[int64][]byte
	listErr     map[string]error
	downloadErr map[int64]error
}

func (f *fakeArtifactAPI) ListArtifacts(_ context.Context, repo string, _ time.Time, _ int) ([]github.Artifact, error) {
	if err := f.listErr[repo]; err != nil {
		return nil, err
	}
	return f.artifacts[repo], nil
}

func (f *fakeArtifactAPI) DownloadArtifact(_ context.Context, _ string, id int64, _ int64) ([]byte, error) {
	if err := f.downloadErr[id]; err != nil {
		return nil, err
	}
	return f.zips[id], nil
}

func TestCollectUsageParsesArtifacts(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	since := now.Add(-48 * time.Hour)

	reviewZip := makeZip(t, map[string]string{
		"runs/20261224T100000Z/run.json":          `{"exitCode":0,"durationMs":1200,"sessionId":"ses_a","model":"m","cost":0.25,"tokens":{"input":100,"output":20,"cache.read":30},"startedAt":"2026-12-24T10:00:00Z","finishedAt":"2026-12-24T10:00:01Z"}`,
		"runs/20261224T100000Z/usage-before.json": usageJSON(1, 5, 10),
		"runs/20261224T100000Z/usage-after.json":  usageJSON(1, 5.5, 12),
	})
	// PR review artifact with two runs in two days.
	prZip := makeZip(t, map[string]string{
		"runs/20261223T090000Z/run.json":          `{"exitCode":0,"durationMs":500,"sessionId":"ses_b","model":"m","cost":0.1,"tokens":{"input":10,"output":5},"startedAt":"2026-12-23T09:00:00Z"}`,
		"runs/20261224T080000Z/run.json":          `{"exitCode":1,"durationMs":700,"sessionId":"ses_c","model":"m","cost":0.05,"tokens":{"input":20,"output":10},"startedAt":"2026-12-24T08:00:00Z"}`,
		"runs/20261224T080000Z/usage-before.json": usageJSON(1, 5, 12),
		"runs/20261224T080000Z/usage-after.json":  usageJSON(1, 5, 12),
	})
	noRunZip := makeZip(t, map[string]string{"smartci.md": "# smartci"})

	api := &fakeArtifactAPI{
		artifacts: map[string][]github.Artifact{
			"a/one": {
				artifact(10, "opencode-ci-123-review-fix", now.Add(-2*time.Hour)),
				artifact(11, "opencode-pr-review-124", now.Add(-10*time.Hour)),
				artifact(12, "opencode-ci-125-run", now.Add(-3*time.Hour)),         // no run.json
				artifact(13, "dist", now.Add(-3*time.Hour)),                        // not opencode
				artifact(14, "opencode-ci-126-review-fix", now.Add(-3*time.Hour)),  // expired
				artifact(15, "opencode-ci-127-review-fix", now.Add(-3*time.Hour)),  // too big
				artifact(16, "opencode-ci-128-review-fix", now.Add(-3*time.Hour)),  // download error
				artifact(17, "opencode-ci-129-review-fix", now.Add(-72*time.Hour)), // before since
				artifact(18, "opencode-ci-130-review-fix", now.Add(-time.Hour)),    // run before since
			},
			"b/two": {
				artifact(20, "opencode-issue-200", now.Add(-5*time.Hour)),
			},
		},
		zips: map[int64][]byte{
			10: reviewZip,
			11: prZip,
			12: noRunZip,
			13: noRunZip,
			14: reviewZip,
			15: reviewZip,
			17: reviewZip,
			18: makeZip(t, map[string]string{
				"runs/old/run.json": `{"exitCode":0,"startedAt":"2026-12-20T00:00:00Z"}`,
			}),
			20: makeZip(t, map[string]string{
				"runs/20261224T050000Z/run.json": `{"exitCode":0,"startedAt":"2026-12-24T05:00:00Z"}`,
			}),
		},
		downloadErr: map[int64]error{16: errFake},
	}
	api.artifacts["a/one"][4].Expired = true
	api.artifacts["a/one"][5].SizeInBytes = 99 << 20

	obs, errs, skipped := CollectUsage(context.Background(), api, []string{"a/one", "b/two"}, UsageCollectOptions{
		Now: now, Since: since, MaxArtifactBytes: 5 << 20,
	})

	if len(errs) != 1 || errs[0].Artifact != 16 || !strings.Contains(errs[0].Error, "fake failure") {
		t.Fatalf("errors = %+v", errs)
	}
	// skipped: no-run 12, dist 13, expired 14, too-big 15, before-since 17, old-run 18
	if skipped != 6 {
		t.Fatalf("skipped = %d, want 6", skipped)
	}
	if len(obs) != 4 {
		t.Fatalf("observations = %d, want 4: %+v", len(obs), obs)
	}

	report := BuildUsageReport("org", now, since, []string{"a/one", "b/two"}, obs, errs, skipped)
	if len(report.Repos) != 2 || report.Repos[0].Repo != "a/one" || report.Repos[1].Repo != "b/two" {
		t.Fatalf("repo order = %+v", report.Repos)
	}
	one := report.Repos[0]
	if one.Runs != 3 {
		t.Fatalf("a/one runs = %d, want 3", one.Runs)
	}
	if one.Observations[0].ArtifactID != 11 || one.Observations[0].StartedAt != "2026-12-23T09:00:00Z" {
		t.Fatalf("observations not sorted by start: %+v", one.Observations)
	}
	if one.Tokens["input"] != 130 || one.Tokens["output"] != 35 || one.Tokens["cache.read"] != 30 {
		t.Fatalf("tokens = %+v", one.Tokens)
	}
	if one.Cost != 0.4 {
		t.Fatalf("cost = %v", one.Cost)
	}
	if one.Windows["monthly"] != 2 {
		t.Fatalf("monthly delta = %v", one.Windows["monthly"])
	}
	if len(one.Daily) != 2 || one.Daily[0].Date != "2026-12-23" || one.Daily[1].Date != "2026-12-24" {
		t.Fatalf("daily = %+v", one.Daily)
	}
	if one.Daily[1].Runs != 2 || one.Daily[1].Tokens["input"] != 120 {
		t.Fatalf("daily[1] = %+v", one.Daily[1])
	}
	if one.FirstAt != "2026-12-23T09:00:00Z" || one.LastAt != "2026-12-24T10:00:00Z" {
		t.Fatalf("bounds = %s .. %s", one.FirstAt, one.LastAt)
	}
	if one.Observations[0].Task != "pr-review" || one.Observations[0].RunID != 124 {
		t.Fatalf("task/run = %+v", one.Observations[0])
	}
	if one.Observations[2].Task != "review-fix" || one.Observations[2].RunID != 123 {
		t.Fatalf("task/run = %+v", one.Observations[2])
	}
	if report.Summary.Runs != 4 || report.Summary.Repos != 2 || report.Summary.SkippedArtifacts != 6 {
		t.Fatalf("summary = %+v", report.Summary)
	}
	if len(report.Errors) != 1 || report.Errors[0].Artifact != 16 {
		t.Fatalf("report errors = %+v", report.Errors)
	}

	// Reversing the observations must not change the report bytes.
	reversed := append([]UsageObservation(nil), obs...)
	for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
		reversed[i], reversed[j] = reversed[j], reversed[i]
	}
	again := BuildUsageReport("org", now, since, []string{"a/one", "b/two"}, reversed, errs, skipped)
	b1, _ := json.Marshal(report)
	b2, _ := json.Marshal(again)
	if !bytes.Equal(b1, b2) {
		t.Fatalf("report not deterministic:\n%s\n%s", b1, b2)
	}

	human := report.Human()
	for _, want := range []string{"opencode usage: org", "REPO", "MONTHLY_PP", "a/one", "2026-12-24", "ERRORS", "artifact=16"} {
		if !strings.Contains(human, want) {
			t.Fatalf("human output missing %q:\n%s", want, human)
		}
	}
}

func TestCollectUsageRecoversTokensFromEvents(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	zipData := makeZip(t, map[string]string{
		"runs/old/run.json": `{"exitCode":0,"sessionId":"ses_old","model":"m","startedAt":"2026-12-24T10:00:00Z"}`,
		"runs/old/events.ndjson": `{"type":"step_finish","part":{"cost":0.5,"tokens":{"input":100,"output":20,"reasoning":5,"cache":{"read":40,"write":0}}}}
{"type":"step_finish","part":{"cost":0.25,"tokens":{"input":10,"output":4,"cache":{"read":6,"write":2}}}}
`,
	})
	api := &fakeArtifactAPI{
		artifacts: map[string][]github.Artifact{
			"a/one": {artifact(30, "opencode-pr-review-900", now.Add(-time.Hour))},
		},
		zips: map[int64][]byte{30: zipData},
	}
	obs, errs, _ := CollectUsage(context.Background(), api, []string{"a/one"}, UsageCollectOptions{
		Now: now, Since: now.Add(-24 * time.Hour),
	})
	if len(errs) != 0 || len(obs) != 1 {
		t.Fatalf("obs=%+v errs=%+v", obs, errs)
	}
	o := obs[0]
	if o.Tokens["input"] != 110 || o.Tokens["output"] != 24 || o.Tokens["cache.read"] != 46 || o.Tokens["cache.write"] != 2 {
		t.Fatalf("tokens = %+v", o.Tokens)
	}
	if o.Cost != 0.75 {
		t.Fatalf("cost = %v", o.Cost)
	}
}

func TestCollectUsageListError(t *testing.T) {
	api := &fakeArtifactAPI{listErr: map[string]error{"a/one": errFake}}
	obs, errs, skipped := CollectUsage(context.Background(), api, []string{"a/one"}, UsageCollectOptions{
		Now: time.Now().UTC(), Since: time.Now().UTC().Add(-time.Hour),
	})
	if len(obs) != 0 || skipped != 0 || len(errs) != 1 || errs[0].Error == "" {
		t.Fatalf("obs=%v errs=%+v skipped=%d", obs, errs, skipped)
	}
}

func TestArtifactTaskNaming(t *testing.T) {
	cases := []struct {
		name string
		id   int64
		task string
		run  int64
	}{
		{"opencode-ci-51586679382-review-fix", 0, "review-fix", 51586679382},
		{"opencode-ci-51587174932-run", 0, "run", 51587174932},
		{"opencode-pr-review-51586679382", 0, "pr-review", 51586679382},
		{"opencode-issue-51580202411", 0, "issue", 51580202411},
		{"opencode-feature-51587174932", 0, "feature", 51587174932},
		{"opencode-harden-51587174932", 0, "harden", 51587174932},
		{"opencode-docs-51587174932", 0, "docs", 51587174932},
		{"opencode-slop-51587174932", 0, "slop", 51587174932},
		{"opencode-failures-51587174932", 0, "failures", 51587174932},
		{"opencode-manual-51587174932", 0, "manual", 51587174932},
		{"opencode-pr-sync-51587174932-7", 0, "pr-sync", 51587174932},
		{"other", 7, "other", 7},
	}
	for _, tc := range cases {
		a := github.Artifact{Name: tc.name}
		a.WorkflowRun.ID = tc.id
		task, run := artifactTask(a)
		if task != tc.task || run != tc.run {
			t.Fatalf("%s -> %q %d, want %q %d", tc.name, task, run, tc.task, tc.run)
		}
		if tc.name != "other" && !isOpencodeArtifact(tc.name) {
			t.Fatalf("%s should be treated as an opencode artifact", tc.name)
		}
	}
	if isOpencodeArtifact("other") {
		t.Fatal("non-opencode artifact must be skipped")
	}
}
