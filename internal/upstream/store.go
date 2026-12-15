package upstream

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// Comment and issue markers. They are HTML comments so they are invisible in
// rendered Markdown; the CLI treats them as the source of truth.
const (
	MarkerLinks      = "<!-- opencode-upstream-links -->"
	MarkerDependents = "<!-- opencode-upstream-dependents -->"
	MarkerUpdates    = "<!-- opencode-upstream-updates -->"
	markerUpstream   = "<!-- opencode-ci:upstream"
	manageBaseURL    = "https://github.com/Cairnstew-Projects/opencode-ci"
)

// Link states.
const (
	StateProposed    = "proposed"
	StatePending     = "pending"
	StateResolved    = "resolved"
	StateWontfix     = "wontfix"
	StateTransferred = "transferred"
	StateUnavailable = "unavailable"
	StateNeedsHuman  = "needs-human"
)

// TrackedLink is one persisted link/proposal.
type TrackedLink struct {
	Repo        string `json:"repo"`
	Number      int    `json:"number,omitempty"`
	Key         string `json:"key"`
	Fingerprint string `json:"fp,omitempty"`
	State       string `json:"state"`
	URL         string `json:"url,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Checked     string `json:"checked,omitempty"`
	// Proposal payload, kept so the tracking comment can be re-rendered after
	// the run artifacts are gone.
	Title        string   `json:"title,omitempty"`
	Kind         string   `json:"kind,omitempty"`
	Severity     string   `json:"severity,omitempty"`
	Summary      string   `json:"summary,omitempty"`
	SuggestedFix string   `json:"suggestedFix,omitempty"`
	Evidence     []string `json:"evidence,omitempty"`
	// Sensitive proposals are never filed, by any actor. The flag is persisted
	// so a later sweep can honour it after the run artifacts are gone.
	Sensitive bool   `json:"sensitive,omitempty"`
	FiledAt   string `json:"filedAt,omitempty"`
}

// Tracking is the machine-readable state stored in the source issue comment.
type Tracking struct {
	Version     int           `json:"v"`
	Attempts    int           `json:"attempts"`
	MaxRestarts int           `json:"maxRestarts,omitempty"`
	Links       []TrackedLink `json:"links"`
}

// ParseTracking finds the tracking comment and its JSON block. A comment marked
// with MarkerLinks but without a parseable block is an error: guessing would
// risk duplicate filings.
func ParseTracking(comments []github.Comment) (Tracking, *github.Comment, error) {
	return parseTracking(comments, false)
}

// ParseTrackingTrusted is ParseTracking restricted to machine-written comments.
//
// Anybody can comment on a public issue, so a human (or a compromised account)
// can paste the tracking marker with a forged link list. That is harmless while
// the comment is only read back by the repository's own action, but the sweep
// and the poller act on it with a cross-repository token. They must only trust a
// comment a bot wrote, which a human cannot impersonate.
func ParseTrackingTrusted(comments []github.Comment) (Tracking, *github.Comment, error) {
	return parseTracking(comments, true)
}

func parseTracking(comments []github.Comment, botsOnly bool) (Tracking, *github.Comment, error) {
	// Prefer the newest tracking comment: an older one may be stale if a human
	// copied it while debugging.
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		if botsOnly && !c.User.IsBot() {
			continue
		}
		if !strings.Contains(c.Body, MarkerLinks) {
			continue
		}
		body := c.Body[strings.Index(c.Body, MarkerLinks)+len(MarkerLinks):]
		body = strings.TrimSpace(body)
		start := strings.Index(body, "```json")
		if start < 0 {
			return Tracking{}, &c, errors.New("upstream: tracking comment has no json block")
		}
		body = body[start+len("```json"):]
		end := strings.Index(body, "```")
		if end < 0 {
			return Tracking{}, &c, errors.New("upstream: tracking comment has an unterminated json block")
		}
		var t Tracking
		if err := json.Unmarshal([]byte(strings.TrimSpace(body[:end])), &t); err != nil {
			return Tracking{}, &c, fmt.Errorf("upstream: parse tracking comment: %w", err)
		}
		if t.Version != 1 {
			return Tracking{}, &c, fmt.Errorf("upstream: tracking comment version %d is not supported", t.Version)
		}
		sort.Slice(t.Links, func(a, b int) bool {
			if t.Links[a].Repo != t.Links[b].Repo {
				return t.Links[a].Repo < t.Links[b].Repo
			}
			return t.Links[a].Key < t.Links[b].Key
		})
		return t, &c, nil
	}
	return Tracking{Version: 1}, nil, nil
}

// Repository returns repo#number (or just repo for proposals).
func (l TrackedLink) Repository() string {
	if l.Number > 0 {
		return fmt.Sprintf("%s#%d", l.Repo, l.Number)
	}
	return l.Repo
}

// FindTracked returns the tracked link for repo+key.
func (t Tracking) FindTracked(repo, key string) (int, bool) {
	for i, l := range t.Links {
		if strings.EqualFold(l.Repo, repo) && l.Key == key {
			return i, true
		}
	}
	return 0, false
}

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

// HasUpstreamMarker reports whether body already carries this link's marker.
func HasUpstreamMarker(body, key string) bool {
	return strings.Contains(body, "opencode-ci:upstream") && strings.Contains(body, "key="+key+" ")
}

// Dependent is one downstream source issue waiting on an upstream issue. It is
// persisted in the reverse-index comment on the upstream issue so an issue
// event can notify every dependent repository without polling.
type Dependent struct {
	Repo     string `json:"repo"`
	Issue    int    `json:"issue"`
	Key      string `json:"key,omitempty"`
	Workflow string `json:"workflow,omitempty"`
	Ref      string `json:"ref,omitempty"`
	Mode     string `json:"mode,omitempty"`
	FiledAt  string `json:"filedAt,omitempty"`
}

// Dependents is the reverse index stored on the upstream issue comment.
type Dependents struct {
	Version    int         `json:"v"`
	Dependents []Dependent `json:"dependents"`
}

// ParseDependents finds the dependents comment and its JSON block.
func ParseDependents(comments []github.Comment) (Dependents, *github.Comment, error) {
	return parseDependents(comments, false)
}

// ParseDependentsTrusted is ParseDependents restricted to bot-authored
// comments. The notifier acts on this index with a cross-repository token, and
// anybody can comment on a public issue with a forged marker.
func ParseDependentsTrusted(comments []github.Comment) (Dependents, *github.Comment, error) {
	return parseDependents(comments, true)
}

func parseDependents(comments []github.Comment, botsOnly bool) (Dependents, *github.Comment, error) {
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		if botsOnly && !c.User.IsBot() {
			continue
		}
		if !strings.Contains(c.Body, MarkerDependents) {
			continue
		}
		body := c.Body[strings.Index(c.Body, MarkerDependents)+len(MarkerDependents):]
		body = strings.TrimSpace(body)
		start := strings.Index(body, "```json")
		if start < 0 {
			return Dependents{}, &c, errors.New("upstream: dependents comment has no json block")
		}
		body = body[start+len("```json"):]
		end := strings.Index(body, "```")
		if end < 0 {
			return Dependents{}, &c, errors.New("upstream: dependents comment has an unterminated json block")
		}
		var d Dependents
		if err := json.Unmarshal([]byte(strings.TrimSpace(body[:end])), &d); err != nil {
			return Dependents{}, &c, fmt.Errorf("upstream: parse dependents comment: %w", err)
		}
		if d.Version != 1 {
			return Dependents{}, &c, fmt.Errorf("upstream: dependents comment version %d is not supported", d.Version)
		}
		sortDependents(d.Dependents)
		return d, &c, nil
	}
	return Dependents{Version: 1}, nil, nil
}

func dependentsMatch(a, b Dependent) bool {
	return strings.EqualFold(a.Repo, b.Repo) && a.Issue == b.Issue && a.Key == b.Key
}

func sortDependents(deps []Dependent) {
	sort.Slice(deps, func(a, b int) bool {
		ra, rb := strings.ToLower(deps[a].Repo), strings.ToLower(deps[b].Repo)
		if ra != rb {
			return ra < rb
		}
		if deps[a].Issue != deps[b].Issue {
			return deps[a].Issue < deps[b].Issue
		}
		return deps[a].Key < deps[b].Key
	})
}

// Upsert merges one dependent by (repo, issue, key), preserving existing
// non-empty dispatch metadata. It reports whether the index changed.
func (d *Dependents) Upsert(dep Dependent) bool {
	if d.Version == 0 {
		d.Version = 1
	}
	for i := range d.Dependents {
		if !dependentsMatch(d.Dependents[i], dep) {
			continue
		}
		cur := &d.Dependents[i]
		changed := false
		for _, field := range []struct {
			dst *string
			src string
		}{
			{&cur.Workflow, dep.Workflow},
			{&cur.Ref, dep.Ref},
			{&cur.Mode, dep.Mode},
			{&cur.FiledAt, dep.FiledAt},
		} {
			if field.src != "" && *field.dst != field.src {
				*field.dst = field.src
				changed = true
			}
		}
		if changed {
			sortDependents(d.Dependents)
		}
		return changed
	}
	d.Dependents = append(d.Dependents, dep)
	sortDependents(d.Dependents)
	return true
}

// RenderDependents renders the upstream-issue reverse-index comment: a human
// summary plus the machine block the notifier reads.
func RenderDependents(d Dependents, baseURL string) string {
	if d.Version == 0 {
		d.Version = 1
	}
	deps := append([]Dependent(nil), d.Dependents...)
	sortDependents(deps)

	var b strings.Builder
	b.WriteString(MarkerDependents)
	b.WriteString("\n### Downstream dependents\n\n")
	if len(deps) == 0 {
		b.WriteString("_None._\n")
	} else {
		b.WriteString("| Repository | Issue | Key |\n|---|---|---|\n")
		for _, dep := range deps {
			issue := "—"
			if dep.Issue > 0 {
				issue = fmt.Sprintf("[#%d](https://github.com/%s/issues/%d)", dep.Issue, dep.Repo, dep.Issue)
			}
			fmt.Fprintf(&b, "| `%s` | %s | `%s` |\n", dep.Repo, issue, dep.Key)
		}
	}
	b.WriteString("\n```json\n")
	data, _ := json.MarshalIndent(d, "", "  ")
	b.Write(data)
	b.WriteString("\n```\n")
	if baseURL != "" {
		fmt.Fprintf(&b, "\n_Managed by [opencode-ci](%s); this comment is updated in place._\n", baseURL)
	}
	return b.String()
}
