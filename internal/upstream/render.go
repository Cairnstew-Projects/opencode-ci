package upstream

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// RenderTracking renders the single source-issue comment: a human summary plus
// the machine block the poller reads.
func RenderTracking(t Tracking, source Source, baseURL string) string {
	if t.Version == 0 {
		t.Version = 1
	}
	links := append([]TrackedLink(nil), t.Links...)
	sort.Slice(links, func(i, j int) bool {
		if links[i].Repo != links[j].Repo {
			return links[i].Repo < links[j].Repo
		}
		return links[i].Key < links[j].Key
	})

	var b strings.Builder
	b.WriteString(MarkerLinks)
	b.WriteString("\n### Upstream links\n\n")
	if len(links) == 0 {
		b.WriteString("_None._\n")
	} else {
		b.WriteString("| Repository | Issue | Key | State |\n|---|---|---|---|\n")
		for _, l := range links {
			issue := "—"
			if l.Number > 0 {
				issue = fmt.Sprintf("#%d", l.Number)
				if l.URL != "" {
					issue = fmt.Sprintf("[#%d](%s)", l.Number, l.URL)
				}
			}
			fmt.Fprintf(&b, "| `%s` | %s | `%s` | `%s` |\n", l.Repo, issue, l.Key, l.State)
		}
	}

	var proposals []TrackedLink
	for _, l := range links {
		if l.State == StateProposed {
			proposals = append(proposals, l)
		}
	}
	if len(proposals) > 0 {
		b.WriteString("\n<details><summary>Proposed upstream issues (not filed)</summary>\n\n")
		for _, l := range proposals {
			fmt.Fprintf(&b, "#### `%s` — %s\n\n", l.Repo, safeText(l.Title))
			if l.Severity != "" || l.Kind != "" {
				fmt.Fprintf(&b, "`%s` / `%s`\n\n", l.Kind, l.Severity)
			}
			if l.Summary != "" {
				fmt.Fprintf(&b, "%s\n\n", safeText(l.Summary))
			}
			if len(l.Evidence) > 0 {
				b.WriteString("Evidence:\n")
				for _, e := range l.Evidence {
					fmt.Fprintf(&b, "- `%s`\n", strings.ReplaceAll(e, "`", "'"))
				}
				b.WriteString("\n")
			}
		}
		b.WriteString("</details>\n")
	}

	b.WriteString("\n```json\n")
	data, _ := json.MarshalIndent(t, "", "  ")
	b.Write(data)
	b.WriteString("\n```\n")

	if baseURL != "" {
		fmt.Fprintf(&b, "\n_Managed by [opencode-ci](%s); this comment is updated in place._\n", baseURL)
	}
	return b.String()
}

// safeText neutralizes HTML and @mentions in model-authored text.
func safeText(s string) string {
	s = strings.NewReplacer(
		"<", "&lt;",
		">", "&gt;",
		"@", "@\u200b",
	).Replace(s)
	return s
}

// UpstreamMarker renders the hidden marker placed at the top of a filed issue.
func UpstreamMarker(l Link, source Source) string {
	return fmt.Sprintf("%s v=1 key=%s fp=%s source=%s -->", markerUpstream, l.Key, l.Fingerprint(), source)
}
