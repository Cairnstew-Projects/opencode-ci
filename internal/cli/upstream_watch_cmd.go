package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/upstream"
)

func (a *app) cmdUpstreamPoll(args []string) int {
	fs := newFlagSet("upstream poll", a.stderr)
	configPath := fs.String("config", "", "config file path")
	repo := fs.String("repo", "", "source repository (default: GITHUB_REPOSITORY)")
	label := fs.String("label", "upstream:pending", "source label to scan")
	tokenEnv := fs.String("token-env", "UPSTREAM_TOKEN", "env var holding the App installation token")
	maxIssues := fs.Int("max", 0, "max source issues per pass (default from config)")
	dispatchWorkflow := fs.String("dispatch-workflow", "", "workflow file to dispatch")
	dispatchRef := fs.String("dispatch-ref", "", "ref to dispatch (default: config)")
	dispatchMode := fs.String("dispatch-mode", "", "mode input for the restarted run")
	dryRun := fs.Bool("dry-run", false, "check and report, dispatch nothing")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream poll: %v\n", err)
		return 1
	}
	sourceRepo := *repo
	if sourceRepo == "" {
		sourceRepo = os.Getenv("GITHUB_REPOSITORY")
	}
	if sourceRepo == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream poll: --repo or GITHUB_REPOSITORY is required")
		return 2
	}
	sourceToken, upstreamToken, fellBack := pollTokens(os.Getenv(*tokenEnv))
	if sourceToken == "" {
		fmt.Fprintf(a.stderr, "opencode-ci upstream poll: GH_TOKEN and %s are required\n", *tokenEnv)
		return 3
	}
	if fellBack {
		a.log.Warn("no App token; polling with GITHUB_TOKEN (same-repository reads and dispatch only)",
			"token_env", *tokenEnv)
	}
	a.registerSecret(sourceToken)
	a.registerSecret(upstreamToken)

	workflow := *dispatchWorkflow
	if workflow == "" {
		workflow = cfg.Upstream.Poll.Workflow
	}
	ref := *dispatchRef
	if ref == "" {
		ref = cfg.Upstream.Poll.Ref
	}
	mode := *dispatchMode
	if mode == "" {
		mode = cfg.Upstream.Poll.Mode
	}
	if mode == "" {
		mode = "fix"
	}
	limit := *maxIssues
	if limit <= 0 {
		limit = cfg.Upstream.Poll.MaxLinks
	}

	sourceClient := github.NewClient(sourceToken)
	dispatch := func(ctx context.Context, source upstream.Source, link upstream.TrackedLink, state string) error {
		// The default workflow is opencode-ci.yml (the one-call defaults
		// workflow); its dispatch inputs are task/issue-number/mode/upstream.
		return sourceClient.DispatchWorkflow(ctx, source.Repo, workflow, ref, map[string]string{
			"task":         "issue-fix",
			"issue-number": strconv.Itoa(source.Issue),
			"mode":         mode,
			"upstream":     state + ":" + link.Repository(),
		})
	}
	res, err := upstream.Poll(context.Background(), upstream.PollOptions{
		SourceRepo:  sourceRepo,
		Label:       *label,
		MaxIssues:   limit,
		MaxRestarts: cfg.Upstream.MaxRestarts,
		DryRun:      *dryRun,
		SourceAPI:   sourceClient,
		Upstream:    github.NewClient(upstreamToken),
		Dispatch:    dispatch,
	})
	if err != nil {
		a.gh.Annotate("error", "upstream poll failed", err.Error())
		fmt.Fprintf(a.stderr, "opencode-ci upstream poll: %v\n", err)
		return errorExit(err)
	}
	_ = a.gh.SetOutputs(map[string]string{
		"pending":     fmt.Sprint(res.Pending),
		"resolved":    fmt.Sprint(res.Resolved),
		"wontfix":     fmt.Sprint(res.Wontfix),
		"needs_human": fmt.Sprint(res.NeedsHuman),
		"restarted":   fmt.Sprint(res.Restarted),
		"skipped":     fmt.Sprint(res.Skipped),
		"dry_run":     fmt.Sprint(*dryRun),
	})
	for _, e := range res.Errors {
		a.gh.Annotate("warning", "upstream poll", e)
		fmt.Fprintf(a.stderr, "opencode-ci upstream poll: %s\n", e)
	}
	_ = a.gh.AppendSummary(fmt.Sprintf("### Upstream poll\n\n- pending: %d\n- resolved: %d\n- wontfix: %d\n- needs-human: %d\n- restarted: %d\n",
		res.Pending, res.Resolved, res.Wontfix, res.NeedsHuman, res.Restarted))
	if *asJSON {
		out, _ := json.MarshalIndent(res, "", "  ")
		fmt.Fprintln(a.stdout, string(out))
	} else {
		fmt.Fprintf(a.stdout, "upstream poll: pending=%d resolved=%d wontfix=%d needs-human=%d restarted=%d\n",
			res.Pending, res.Resolved, res.Wontfix, res.NeedsHuman, res.Restarted)
	}
	if len(res.Errors) > 0 {
		return 1
	}
	return 0
}

// cmdUpstreamNotify applies a closed upstream issue's outcome to every
// downstream source issue recorded in its dependents comment. It is the
// event-driven counterpart to `upstream poll`.
func (a *app) cmdUpstreamNotify(args []string) int {
	fs := newFlagSet("upstream notify", a.stderr)
	configPath := fs.String("config", "", "config file path")
	repo := fs.String("repo", "", "upstream repository (default: GITHUB_REPOSITORY)")
	issue := fs.Int("issue", 0, "upstream issue number (default: GITHUB_EVENT_PATH)")
	tokenEnv := fs.String("token-env", "UPSTREAM_TOKEN", "env var holding the App installation token")
	dispatchWorkflow := fs.String("dispatch-workflow", "", "fallback workflow file to dispatch")
	dispatchRef := fs.String("dispatch-ref", "", "fallback ref to dispatch")
	dispatchMode := fs.String("dispatch-mode", "", "fallback mode input for the restarted run")
	dryRun := fs.Bool("dry-run", false, "report only; write nothing and dispatch nothing")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream notify: %v\n", err)
		return 1
	}
	upstreamRepo := *repo
	if upstreamRepo == "" {
		upstreamRepo = os.Getenv("GITHUB_REPOSITORY")
	}
	upstreamIssue := *issue
	if upstreamIssue == 0 {
		upstreamIssue = issueFromEvent()
	}
	if upstreamRepo == "" || upstreamIssue <= 0 {
		fmt.Fprintln(a.stderr, "opencode-ci upstream notify: upstream repository and issue are required")
		return 2
	}
	localToken, downstreamToken, fellBack := pollTokens(os.Getenv(*tokenEnv))
	if localToken == "" {
		fmt.Fprintf(a.stderr, "opencode-ci upstream notify: GH_TOKEN and %s are required\n", *tokenEnv)
		return 3
	}
	if fellBack {
		a.log.Warn("no App token; notifying with GITHUB_TOKEN (same-repository downstream writes only)",
			"token_env", *tokenEnv)
	}
	a.registerSecret(localToken)
	a.registerSecret(downstreamToken)

	sourceClient := github.NewClient(downstreamToken)
	dispatch := func(ctx context.Context, source upstream.Source, link upstream.TrackedLink, state string, dep upstream.Dependent) error {
		workflow := dep.Workflow
		if workflow == "" {
			workflow = *dispatchWorkflow
		}
		if workflow == "" {
			workflow = cfg.Upstream.Poll.Workflow
		}
		if workflow == "" {
			workflow = "opencode-ci.yml"
		}
		ref := dep.Ref
		if ref == "" {
			ref = *dispatchRef
		}
		if ref == "" {
			ref = cfg.Upstream.Poll.Ref
		}
		mode := dep.Mode
		if mode == "" {
			mode = *dispatchMode
		}
		if mode == "" {
			mode = cfg.Upstream.Poll.Mode
		}
		if mode == "" {
			mode = "fix"
		}
		return sourceClient.DispatchWorkflow(ctx, source.Repo, workflow, ref, map[string]string{
			"task":         "issue-fix",
			"issue-number": strconv.Itoa(source.Issue),
			"mode":         mode,
			"upstream":     state + ":" + link.Repository(),
		})
	}
	res, err := upstream.Notify(context.Background(), upstream.NotifyOptions{
		UpstreamRepo:  upstreamRepo,
		UpstreamIssue: upstreamIssue,
		MaxRestarts:   cfg.Upstream.MaxRestarts,
		DryRun:        *dryRun,
		UpstreamAPI:   github.NewClient(localToken),
		SourceAPI:     sourceClient,
		Dispatch:      dispatch,
	})
	if err != nil {
		a.gh.Annotate("error", "upstream notify failed", err.Error())
		fmt.Fprintf(a.stderr, "opencode-ci upstream notify: %v\n", err)
		return errorExit(err)
	}
	_ = a.gh.SetOutputs(map[string]string{
		"state":       res.State,
		"dependents":  fmt.Sprint(res.Dependents),
		"resolved":    fmt.Sprint(res.Resolved),
		"wontfix":     fmt.Sprint(res.Wontfix),
		"reopened":    fmt.Sprint(res.Reopened),
		"needs_human": fmt.Sprint(res.NeedsHuman),
		"restarted":   fmt.Sprint(res.Restarted),
		"skipped":     fmt.Sprint(res.Skipped),
		"dry_run":     fmt.Sprint(*dryRun),
	})
	for _, e := range res.Errors {
		a.gh.Annotate("warning", "upstream notify", e)
		fmt.Fprintf(a.stderr, "opencode-ci upstream notify: %s\n", e)
	}
	_ = a.gh.AppendSummary(fmt.Sprintf("### Upstream notify\n\n- state: %s\n- dependents: %d\n- resolved: %d\n- wontfix: %d\n- reopened: %d\n- needs-human: %d\n- restarted: %d\n",
		res.State, res.Dependents, res.Resolved, res.Wontfix, res.Reopened, res.NeedsHuman, res.Restarted))
	if *asJSON {
		out, _ := json.MarshalIndent(res, "", "  ")
		fmt.Fprintln(a.stdout, string(out))
	} else {
		state := res.State
		if state == "" {
			state = "noop"
		}
		fmt.Fprintf(a.stdout, "upstream notify: state=%s dependents=%d resolved=%d wontfix=%d reopened=%d needs-human=%d restarted=%d skipped=%d\n",
			state, res.Dependents, res.Resolved, res.Wontfix, res.Reopened, res.NeedsHuman, res.Restarted, res.Skipped)
	}
	if len(res.Errors) > 0 {
		return 1
	}
	return 0
}

// cmdUpstreamBroadcast appends one upstream release/update to each subscribed
// downstream repository's digest issue (label upstream:updates).
func (a *app) cmdUpstreamBroadcast(args []string) int {
	fs := newFlagSet("upstream broadcast", a.stderr)
	configPath := fs.String("config", "", "config file path")
	repo := fs.String("repo", "", "upstream repository (default: GITHUB_REPOSITORY)")
	event := fs.String("event", "release", "upstream event kind")
	tag := fs.String("tag", "", "release tag or ref (default: release event payload)")
	sha := fs.String("sha", "", "commit SHA (alternative dedupe key to tag)")
	url := fs.String("url", "", "link to the release/commit (default: release event payload)")
	title := fs.String("title", "", "update title (default: release event payload)")
	summary := fs.String("summary", "", "short update summary (default: release event body)")
	tokenEnv := fs.String("token-env", "UPSTREAM_TOKEN", "env var holding the App installation token")
	dryRun := fs.Bool("dry-run", false, "report what would be posted, write nothing")
	asJSON := fs.Bool("json", false, "print JSON")
	var to stringList
	fs.Var(&to, "to", "subscriber owner/name (repeatable; overrides config subscriptions)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream broadcast: %v\n", err)
		return 1
	}
	upstreamRepo := *repo
	if upstreamRepo == "" {
		upstreamRepo = os.Getenv("GITHUB_REPOSITORY")
	}
	if upstreamRepo == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream broadcast: --repo or GITHUB_REPOSITORY is required")
		return 2
	}
	ev := releaseFromEvent()
	tagName := *tag
	if tagName == "" {
		tagName = ev.Release.TagName
	}
	shaName := *sha
	urlName := *url
	if urlName == "" {
		urlName = ev.Release.HTMLURL
	}
	titleName := *title
	if titleName == "" {
		titleName = ev.Release.Name
	}
	if titleName == "" {
		titleName = tagName
	}
	summaryText := *summary
	if summaryText == "" {
		summaryText = ev.Release.Body
	}
	if len(summaryText) > 2000 {
		summaryText = summaryText[:2000] + "\n…"
	}
	if tagName == "" && shaName == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream broadcast: --tag or --sha is required (or run from a release event)")
		return 2
	}

	var subscribers []string
	if len(to) > 0 {
		subscribers = to
	} else {
		for _, sub := range cfg.Upstream.Subscriptions {
			if !strings.EqualFold(sub.Upstream, upstreamRepo) {
				continue
			}
			if len(sub.Events) > 0 && !eventAllowed(sub.Events, *event) {
				continue
			}
			subscribers = append(subscribers, sub.Repo)
		}
	}

	_, token, fellBack := pollTokens(os.Getenv(*tokenEnv))
	if token == "" {
		fmt.Fprintf(a.stderr, "opencode-ci upstream broadcast: GH_TOKEN and %s are required\n", *tokenEnv)
		return 3
	}
	if fellBack {
		a.log.Warn("no App token; broadcasting with GITHUB_TOKEN (same-repository digest only)",
			"token_env", *tokenEnv)
	}
	a.registerSecret(token)

	client := github.NewClient(token)
	res, err := upstream.Broadcast(context.Background(), upstream.BroadcastOptions{
		UpstreamRepo: upstreamRepo,
		Event:        *event,
		Tag:          tagName,
		SHA:          shaName,
		URL:          urlName,
		Title:        titleName,
		Summary:      summaryText,
		Subscribers:  subscribers,
		DryRun:       *dryRun,
		API:          client,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream broadcast: %v\n", err)
		return errorExit(err)
	}
	_ = a.gh.SetOutputs(map[string]string{
		"subscribers":     fmt.Sprint(res.Subscribers),
		"digests_created": fmt.Sprint(res.DigestsCreated),
		"posted":          fmt.Sprint(res.Posted),
		"skipped":         fmt.Sprint(res.Skipped),
		"dry_run":         fmt.Sprint(*dryRun),
	})
	for _, e := range res.Errors {
		a.gh.Annotate("warning", "upstream broadcast", e)
		fmt.Fprintf(a.stderr, "opencode-ci upstream broadcast: %s\n", e)
	}
	_ = a.gh.AppendSummary(fmt.Sprintf("### Upstream broadcast\n\n- subscribers: %d\n- digest issues created: %d\n- posted: %d\n- skipped: %d\n",
		res.Subscribers, res.DigestsCreated, res.Posted, res.Skipped))
	if *asJSON {
		out, _ := json.MarshalIndent(res, "", "  ")
		fmt.Fprintln(a.stdout, string(out))
	} else {
		fmt.Fprintf(a.stdout, "upstream broadcast: subscribers=%d digests-created=%d posted=%d skipped=%d\n",
			res.Subscribers, res.DigestsCreated, res.Posted, res.Skipped)
	}
	if len(res.Errors) > 0 && res.Posted == 0 {
		return 1
	}
	return 0
}

func eventAllowed(events []string, event string) bool {
	for _, e := range events {
		if e == "*" || strings.EqualFold(e, event) {
			return true
		}
	}
	return false
}

func releaseFromEvent() struct {
	Release struct {
		TagName string `json:"tag_name"`
		Name    string `json:"name"`
		HTMLURL string `json:"html_url"`
		Body    string `json:"body"`
	} `json:"release"`
} {
	var ev struct {
		Release struct {
			TagName string `json:"tag_name"`
			Name    string `json:"name"`
			HTMLURL string `json:"html_url"`
			Body    string `json:"body"`
		} `json:"release"`
	}
	path := os.Getenv("GITHUB_EVENT_PATH")
	if path == "" {
		return ev
	}
	data, err := readFileLimited(path, maxEventBytes)
	if err != nil {
		return ev
	}
	_ = json.Unmarshal(data, &ev)
	return ev
}

// cmdUpstreamBackfill writes dependents comments for pre-existing pending links
// so event-driven notify covers issues filed before the reverse index existed.
func (a *app) cmdUpstreamBackfill(args []string) int {
	fs := newFlagSet("upstream backfill", a.stderr)
	configPath := fs.String("config", "", "config file path")
	owner := fs.String("owner", "", "owner whose repositories to scan (default: GITHUB_REPOSITORY_OWNER or config)")
	label := fs.String("label", "upstream:pending", "source label marking pending links")
	maxIssues := fs.Int("max", 0, "max source issues per pass (default 100)")
	tokenEnv := fs.String("token-env", "UPSTREAM_TOKEN", "env var holding the App installation token")
	dryRun := fs.Bool("dry-run", false, "report what would be written, write nothing")
	asJSON := fs.Bool("json", false, "print JSON")
	var repos stringList
	fs.Var(&repos, "repo", "restrict to this owner/name (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream backfill: %v\n", err)
		return 1
	}
	_, token, fellBack := pollTokens(os.Getenv(*tokenEnv))
	if token == "" {
		fmt.Fprintf(a.stderr, "opencode-ci upstream backfill: GH_TOKEN and %s are required\n", *tokenEnv)
		return 3
	}
	if fellBack {
		a.log.Warn("no App token; backfilling with GITHUB_TOKEN (same-owner public repositories only)",
			"token_env", *tokenEnv)
	}
	a.registerSecret(token)

	scanOwner := strings.TrimSpace(*owner)
	if scanOwner == "" {
		scanOwner = strings.TrimSpace(os.Getenv("GITHUB_REPOSITORY_OWNER"))
	}
	if scanOwner == "" {
		for _, o := range cfg.Upstream.Owners {
			if !strings.Contains(o, "/") && !strings.Contains(o, "*") {
				scanOwner = o
				break
			}
		}
	}
	if scanOwner == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream backfill: --owner, GITHUB_REPOSITORY_OWNER, or upstream.owners is required")
		return 2
	}

	client := github.NewClient(token)
	res, err := upstream.Backfill(context.Background(), upstream.BackfillOptions{
		Owner:            scanOwner,
		Repos:            repos,
		Label:            *label,
		MaxIssues:        *maxIssues,
		DryRun:           *dryRun,
		Search:           client,
		API:              client,
		DispatchWorkflow: cfg.Upstream.Poll.Workflow,
		DispatchRef:      cfg.Upstream.Poll.Ref,
		DispatchMode:     cfg.Upstream.Poll.Mode,
		Policy: upstream.Policy{
			Owners:   cfg.Upstream.Owners,
			Repos:    cfg.Upstream.Repos,
			Deny:     cfg.Upstream.Deny,
			MaxLinks: cfg.Upstream.MaxLinksPerIssue,
		},
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream backfill: %v\n", err)
		return errorExit(err)
	}
	out := map[string]any{
		"scanned":    res.Scanned,
		"backfilled": res.Backfilled,
		"skipped":    res.Skipped,
		"errors":     res.Errors,
	}
	if *asJSON {
		_ = writeJSON(a.stdout, out)
	} else {
		fmt.Fprintf(a.stdout, "upstream backfill: scanned=%d backfilled=%d skipped=%d\n",
			res.Scanned, res.Backfilled, res.Skipped)
	}
	for _, e := range res.Errors {
		a.log.Warn("backfill", "error", e)
	}
	_ = a.gh.SetOutputs(map[string]string{
		"scanned":    strconv.Itoa(res.Scanned),
		"backfilled": strconv.Itoa(res.Backfilled),
		"skipped":    strconv.Itoa(res.Skipped),
	})
	if len(res.Errors) > 0 && res.Backfilled == 0 {
		return 1
	}
	return 0
}
