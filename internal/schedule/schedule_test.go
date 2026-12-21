package schedule

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	tm, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

func boolPtr(v bool) *bool { return &v }

func TestPlanDefaultsSunday(t *testing.T) {
	at := mustTime(t, "2026-12-20T18:11:00Z") // Sunday, anchor parity is off day
	plan, err := PlanGroup("day", Group{}, Input{At: at})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Actions[ActionImplement].Due {
		t.Fatal("implement should run every day")
	}
	if plan.Actions[ActionHarden].Due {
		t.Fatal("harden should be off on an odd anchor day")
	}
	if plan.Actions[ActionDocs].Due {
		t.Fatal("docs should wait for Monday")
	}
	if plan.Actions[ActionSlop].Due {
		t.Fatal("slop should wait for Wednesday")
	}
	if got := plan.Actions[ActionDocs].Day; got != "Monday" {
		t.Fatalf("docs day = %q", got)
	}
	if got := plan.Actions[ActionSlop].Day; got != DefaultSlopDay {
		t.Fatalf("slop day = %q", got)
	}
	if got := plan.Actions[ActionHarden].Anchor; got != DefaultHardenAnchor {
		t.Fatalf("harden anchor = %q", got)
	}
}

func TestPlanDefaultsMonday(t *testing.T) {
	at := mustTime(t, "2026-12-21T18:11:00Z") // Monday, even anchor day
	plan, err := PlanGroup("day", Group{}, Input{At: at})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{ActionImplement, ActionHarden, ActionDocs} {
		if !plan.Actions[id].Due {
			t.Fatalf("%s should be due on Monday (even parity): %+v", id, plan.Actions[id])
		}
	}
	if plan.Actions[ActionSlop].Due {
		t.Fatal("slop should not be due on Monday")
	}
}

func TestPlanSlopWednesday(t *testing.T) {
	at := mustTime(t, "2026-12-23T18:11:00Z") // Wednesday
	plan, err := PlanGroup("day", Group{}, Input{At: at})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Actions[ActionSlop].Due || plan.Actions[ActionSlop].Template != "deslop" {
		t.Fatalf("slop should be due on Wednesday with the deslop template: %+v", plan.Actions[ActionSlop])
	}
	if plan.Actions[ActionDocs].Due {
		t.Fatal("docs should not be due on Wednesday")
	}
}

func TestPlanOverridesAndExtension(t *testing.T) {
	g := Group{
		Actions: map[string]ActionOverride{
			ActionImplement: {Enabled: boolPtr(false)},
			ActionDocs:      {Cadence: CadenceWeekly, Day: "Friday", Template: "docs-local"},
		},
		Extend: map[string]Extension{
			"deps-audit": {
				Cadence:        CadenceWeekly,
				Day:            "Friday",
				Run:            "scripts/deps-audit.sh",
				TimeoutMinutes: 20,
			},
			"nightly": {
				Cadence: CadenceAlways,
				Run:     "scripts/nightly.sh",
			},
		},
	}
	at := mustTime(t, "2026-12-18T18:11:00Z") // Friday
	plan, err := PlanGroup("day", g, Input{At: at})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Actions[ActionImplement].Due {
		t.Fatal("disabled implement must not be due")
	}
	if !plan.Actions[ActionDocs].Due || plan.Actions[ActionDocs].Template != "docs-local" {
		t.Fatalf("docs override not applied: %+v", plan.Actions[ActionDocs])
	}
	if len(plan.Extensions) != 2 || plan.Extensions[0].ID != "deps-audit" {
		t.Fatalf("extensions are not sorted by id: %+v", plan.Extensions)
	}
	if !plan.Extensions[0].Due || plan.Extensions[0].TimeoutMinutes != 20 {
		t.Fatalf("weekly extension should be due on Friday: %+v", plan.Extensions[0])
	}
	if !plan.Extensions[1].Due || plan.Extensions[1].TimeoutMinutes != DefaultExtensionTimeoutMinutes {
		t.Fatalf("always extension default timeout: %+v", plan.Extensions[1])
	}
}

func TestPlanWorkflowInputsWin(t *testing.T) {
	g := Group{Actions: map[string]ActionOverride{
		ActionImplement: {Enabled: boolPtr(false), Template: "config-template"},
		ActionDocs:      {Cadence: CadenceWeekly, Day: "Tuesday"},
	}}
	at := mustTime(t, "2026-12-18T18:11:00Z") // Friday
	plan, err := PlanGroup("day", g, Input{
		At:                at,
		EnableImplement:   boolPtr(true), // config disabled remains disabled (disable wins)
		ImplementTemplate: "workflow-template",
		DocsCadence:       CadenceWeekly,
		DocsDay:           "Friday",
		HardenAnchor:      "2026-12-10", // parity flips to run on 2026-12-18
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Actions[ActionImplement].Due {
		t.Fatal("workflow cannot re-enable an action disabled in config")
	}
	if plan.Actions[ActionImplement].Template != "workflow-template" {
		t.Fatalf("workflow template should win: %+v", plan.Actions[ActionImplement])
	}
	if !plan.Actions[ActionDocs].Due || plan.Actions[ActionDocs].Day != "Friday" {
		t.Fatalf("workflow docs day should win: %+v", plan.Actions[ActionDocs])
	}
	if !plan.Actions[ActionHarden].Due {
		t.Fatalf("workflow anchor should change parity: %+v", plan.Actions[ActionHarden])
	}
}

func TestPlanAnyGroupRunsBuiltins(t *testing.T) {
	at := mustTime(t, "2026-12-21T03:00:00Z")
	plan, err := PlanGroup("night", Group{Actions: map[string]ActionOverride{
		ActionImplement: {Enabled: boolPtr(false)},
	}}, Input{At: at})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Group != "night" || plan.Actions[ActionImplement].Due {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if !plan.Actions[ActionDocs].Due {
		t.Fatal("docs should still run on Monday in a custom group")
	}
}

func TestValidateGroupErrors(t *testing.T) {
	cases := map[string]struct {
		name  string
		group Group
		want  string
	}{
		"bad group": {name: "Day", group: Group{}, want: "group name"},
		"unknown action": {name: "day", group: Group{Actions: map[string]ActionOverride{
			"review": {},
		}}, want: "unknown built-in action"},
		"extension collision": {name: "day", group: Group{Extend: map[string]Extension{
			"docs": {Run: "true"},
		}}, want: "reserved"},
		"empty run": {name: "day", group: Group{Extend: map[string]Extension{
			"audit": {},
		}}, want: "run must not be empty"},
		"bad ext id": {name: "day", group: Group{Extend: map[string]Extension{
			"Bad_ID": {Run: "true"},
		}}, want: "extension id"},
		"bad timeout": {name: "day", group: Group{Extend: map[string]Extension{
			"audit": {Run: "true", TimeoutMinutes: MaxExtensionTimeoutMinutes + 1},
		}}, want: "timeoutMinutes"},
		"weekly no day": {name: "day", group: Group{Actions: map[string]ActionOverride{
			ActionImplement: {Cadence: CadenceWeekly},
		}}, want: "day must be a weekday"},
		"every-other no anchor": {name: "day", group: Group{Extend: map[string]Extension{
			"audit": {Run: "true", Cadence: CadenceEveryOtherDay},
		}}, want: "requires anchor"},
		"bad anchor": {name: "day", group: Group{Actions: map[string]ActionOverride{
			ActionHarden: {Cadence: CadenceEveryOtherDay, Anchor: "2026-13-40"},
		}}, want: "anchor must be YYYY-MM-DD"},
		"bad cadence": {name: "day", group: Group{Extend: map[string]Extension{
			"audit": {Run: "true", Cadence: "hourly"},
		}}, want: "cadence must be"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := ValidateGroup(tc.name, tc.group)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestValidateAcceptsDefaultsMerged(t *testing.T) {
	g := Group{Actions: map[string]ActionOverride{
		ActionDocs:   {Cadence: CadenceWeekly}, // inherits Monday
		ActionHarden: {Cadence: CadenceEveryOtherDay},
	}}
	if err := ValidateGroup("day", g); err != nil {
		t.Fatalf("valid overrides rejected: %v", err)
	}
}

func TestPlanRequiresTimestamp(t *testing.T) {
	if _, err := PlanGroup("day", Group{}, Input{}); err == nil {
		t.Fatal("expected missing timestamp error")
	}
}

func TestPlanJSONStableKeys(t *testing.T) {
	at := mustTime(t, "2026-12-21T18:11:00Z")
	plan, err := PlanGroup("day", Group{}, Input{At: at})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"implement"`, `"harden"`, `"docs"`, `"slop"`, `"extensions":[]`} {
		if !strings.Contains(string(data), key) {
			t.Fatalf("plan JSON lacks %s: %s", key, data)
		}
	}
}
