package network

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBuildReportDeterministic(t *testing.T) {
	now := nowFixture()
	since := now.Add(-24 * time.Hour)
	outputs := []Output{
		{Checks: []Check{
			{Repo: "b/r", ID: "x", Level: LevelWarn, Detail: "w"},
			{Repo: "", ID: "usage-weekly", Level: LevelFail, Detail: "f"},
			{Repo: "a/r", ID: "y", Level: LevelPass, Detail: "p"},
		}, Metrics: []Metric{
			{Scope: "b/r", ID: "runs.total", Value: 2, Unit: UnitCount},
			{Scope: "a/r", ID: "usage.monthly.percent", Value: 12.5, Unit: UnitPercent},
		}},
		{Checks: []Check{{Repo: "a/r", ID: "z", Level: LevelPass, Detail: "p"}}},
	}
	first := BuildReport("Org", now, since, []string{"a/r", "b/r"}, outputs)
	second := BuildReport("Org", now, since, []string{"a/r", "b/r"}, outputs)

	var b1, b2 bytes.Buffer
	if err := json.NewEncoder(&b1).Encode(first); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(&b2).Encode(second); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b1.Bytes(), b2.Bytes()) {
		t.Fatalf("report is not deterministic:\n%s\n%s", b1.String(), b2.String())
	}

	wantOrder := []string{"|usage-weekly", "a/r|y", "a/r|z", "b/r|x"}
	var got []string
	for _, c := range first.Checks {
		got = append(got, c.Repo+"|"+c.ID)
	}
	if strings.Join(got, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("checks order = %v want %v", got, wantOrder)
	}
	if first.Metrics[0].Scope != "a/r" || first.Metrics[1].Scope != "b/r" {
		t.Fatalf("metrics order = %+v", first.Metrics)
	}
	if first.Summary.Checks != 4 || first.Summary.Pass != 2 || first.Summary.Warn != 1 || first.Summary.Fail != 1 || first.Summary.Repos != 2 {
		t.Fatalf("summary = %+v", first.Summary)
	}
	if first.Window.DurationSeconds != 86400 {
		t.Fatalf("window = %+v", first.Window)
	}
}

func TestReportHumanRendering(t *testing.T) {
	now := nowFixture()
	report := BuildReport("Org", now, now.Add(-time.Hour), []string{"a/r"}, []Output{{
		Checks:  []Check{{Repo: "a/r", ID: "workflow-active", Level: LevelPass, Detail: "workflow active"}},
		Metrics: []Metric{{Scope: "network", ID: "usage.monthly.percent", Value: 12.5, Unit: UnitPercent}},
	}})
	human := report.Human()
	for _, want := range []string{
		"network: Org", "repos: 1", "REPO", "CHECK", "a/r", "workflow-active", "PASS",
		"SCOPE", "METRIC", "network", "usage.monthly.percent", "12.5", "percent",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("human output missing %q:\n%s", want, human)
		}
	}
}
