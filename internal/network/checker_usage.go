package network

import (
	"fmt"
	"strconv"

	"github.com/Cairnstew-Projects/opencode-ci/internal/gate"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

// UsageChecker evaluates the OpenCode Go usage snapshot against the gate
// policy. It reuses gate.Evaluate so thresholds and the pace cap agree with
// `opencode-ci gate`.
type UsageChecker struct{}

func (UsageChecker) ID() string { return "usage" }

func (UsageChecker) Description() string {
	return "OpenCode Go usage windows against the gate soft/hard caps"
}

func (UsageChecker) Evaluate(in Input) Output {
	var out Output
	policy := in.Policy
	res := gate.Evaluate(policy, in.Usage, in.UsageErr, in.Now, nil)

	if !res.UsageOK {
		level := LevelPass
		switch res.Decision {
		case gate.DecisionBlock:
			level = LevelFail
		case gate.DecisionWarn:
			level = LevelWarn
		}
		return Output{Checks: []Check{{Repo: "", ID: "usage", Level: level, Detail: "usage unavailable: " + res.UsageError}}}
	}

	for _, name := range usage.WindowNames {
		wr, ok := res.Windows[name]
		if !ok {
			continue
		}
		// gate.WindowResult.Level does not carry soft-threshold warnings in
		// every case, so derive the level from the reasons for this window.
		level := LevelPass
		reasonDetail := ""
		for _, r := range res.Reasons {
			if r.Window != name {
				continue
			}
			switch r.Level {
			case gate.LevelBlock:
				level = LevelFail
			case gate.LevelWarn:
				if level == LevelPass {
					level = LevelWarn
				}
			}
			if reasonDetail == "" {
				reasonDetail = r.Message
			}
		}
		detail := fmt.Sprintf("%.1f%% (soft %s, hard %s, status %s, resets %s)",
			wr.Percent, capText(wr.Soft), capText(wr.Hard), emptyDash(wr.Status), emptyDash(wr.ResetsAt))
		if reasonDetail != "" {
			detail += "; " + reasonDetail
		}
		out.Checks = append(out.Checks, Check{Repo: "", ID: "usage-" + name, Level: level, Detail: detail})
		out.Metrics = append(out.Metrics, Metric{
			Scope:  "network",
			ID:     "usage." + name + ".percent",
			Value:  wr.Percent,
			Unit:   UnitPercent,
			Detail: fmt.Sprintf("status=%s resets=%s", emptyDash(wr.Status), emptyDash(wr.ResetsAt)),
		})
	}
	return out
}

func capText(v *float64) string {
	if v == nil {
		return "—"
	}
	return strconv.FormatFloat(*v, 'f', -1, 64) + "%"
}

func emptyDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}
