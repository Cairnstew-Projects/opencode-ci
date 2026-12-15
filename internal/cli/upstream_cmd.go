package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/upstream"
)

const maxSpecBytes = 32 * 1024

func (a *app) cmdUpstream(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, "opencode-ci upstream: want file|init|status|poll|notify|backfill|broadcast|sweep|doctor\n")
		return 2
	}
	switch args[0] {
	case "file":
		return a.cmdUpstreamFile(args[1:])
	case "init":
		return a.cmdUpstreamInit(args[1:])
	case "status":
		return a.cmdUpstreamStatus(args[1:])
	case "poll":
		return a.cmdUpstreamPoll(args[1:])
	case "notify":
		return a.cmdUpstreamNotify(args[1:])
	case "backfill":
		return a.cmdUpstreamBackfill(args[1:])
	case "broadcast":
		return a.cmdUpstreamBroadcast(args[1:])
	case "doctor":
		return a.cmdUpstreamDoctor(args[1:])
	case "sweep":
		return a.cmdUpstreamSweep(args[1:])
	case "help", "-h", "--help":
		fmt.Fprint(a.stdout, `Usage:
  opencode-ci upstream file   --spec PATH --issue N [--mode propose|file]
  opencode-ci upstream init   [--repo OWNER/NAME]
  opencode-ci upstream status --issue N [--json]
  opencode-ci upstream poll   [--dry-run] [--json]
  opencode-ci upstream notify [--repo OWNER/NAME] [--issue N] [--dry-run] [--json]
  opencode-ci upstream backfill [--owner O] [--repo OWNER/NAME]... [--dry-run] [--json]
  opencode-ci upstream broadcast [--repo OWNER/NAME] [--tag TAG] [--sha SHA] [--dry-run] [--json]
  opencode-ci upstream sweep  [--owner O] [--repo OWNER/NAME]... [--dry-run] [--json]
  opencode-ci upstream doctor [--json]
`)
		return 0
	default:
		fmt.Fprintf(a.stderr, "opencode-ci upstream: unknown subcommand %q\n", args[0])
		return 2
	}
}

func (a *app) cmdUpstreamFile(args []string) int {
	fs := newFlagSet("upstream file", a.stderr)
	configPath := fs.String("config", "", "config file path")
	specPath := fs.String("spec", "", "path to the upstream.json artifact")
	issue := fs.Int("issue", 0, "source issue number (default: GITHUB_EVENT_PATH)")
	repo := fs.String("repo", "", "source repository (default: GITHUB_REPOSITORY)")
	mode := fs.String("mode", "", "propose|file (default from config)")
	tokenEnv := fs.String("token-env", "UPSTREAM_TOKEN", "env var holding the App installation token")
	max := fs.Int("max", 0, "max writes this run (default from config)")
	dryRun := fs.Bool("dry-run", false, "validate and print, write nothing")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	var allow stringList
	fs.Var(&allow, "allow", "extra owner/name or owner/* write target (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *specPath == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream file: --spec is required")
		return 2
	}
	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream file: %v\n", err)
		return 1
	}

	specData, err := os.ReadFile(*specPath)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintf(a.stdout, "upstream %s: no findings (%s is absent)\n", *repo, *specPath)
			_ = a.gh.SetOutputs(map[string]string{"filed": "0", "updated": "0", "proposed": "0", "skipped": "0", "pending": "0"})
			return 0
		}
		fmt.Fprintf(a.stderr, "opencode-ci upstream file: read spec: %v\n", err)
		return 1
	}
	if len(specData) > maxSpecBytes {
		a.gh.Annotate("error", "upstream spec too large", fmt.Sprintf("%s is %d bytes (max %d)", *specPath, len(specData), maxSpecBytes))
		return 4
	}
	spec, err := upstream.ParseSpec(specData)
	if err != nil {
		a.gh.Annotate("error", "invalid upstream spec", err.Error())
		fmt.Fprintf(a.stderr, "opencode-ci upstream file: %v\n", err)
		return 4
	}
	if err := spec.ValidateFields(); err != nil {
		a.gh.Annotate("error", "invalid upstream spec", err.Error())
		fmt.Fprintf(a.stderr, "opencode-ci upstream file: %v\n", err)
		return 4
	}

	src := upstream.Source{Repo: *repo, Issue: *issue}
	if src.Repo == "" {
		src.Repo = os.Getenv("GITHUB_REPOSITORY")
	}
	if src.Issue == 0 {
		src.Issue = issueFromEvent()
	}
	if src.Repo == "" || src.Issue <= 0 {
		fmt.Fprintln(a.stderr, "opencode-ci upstream file: source repository and issue are required")
		return 2
	}

	runMode := *mode
	if runMode == "" {
		runMode = cfg.Upstream.Mode
	}
	if runMode == "" {
		runMode = "propose"
	}
	if runMode != "propose" && runMode != "file" {
		fmt.Fprintf(a.stderr, "opencode-ci upstream file: mode must be propose|file, got %q\n", runMode)
		return 2
	}
	if runMode == "file" && !cfg.Upstream.Enabled {
		fmt.Fprintln(a.stderr, "opencode-ci upstream file: mode=file requires upstream.enabled=true in .opencode-ci.json")
		return 4
	}

	sourceToken := firstEnv("GH_TOKEN", "GITHUB_TOKEN")
	if sourceToken == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream file: GH_TOKEN or GITHUB_TOKEN is required")
		return 3
	}
	upstreamToken := os.Getenv(*tokenEnv)
	if runMode == "file" && upstreamToken == "" {
		fmt.Fprintf(a.stderr, "opencode-ci upstream file: %s is required for mode=file\n", *tokenEnv)
		return 3
	}
	a.gh.Mask(sourceToken)
	if upstreamToken != "" {
		a.gh.Mask(upstreamToken)
	}

	policy := upstream.Policy{
		Owners:   cfg.Upstream.Owners,
		Repos:    append(append([]string{}, cfg.Upstream.Repos...), allow...),
		Deny:     cfg.Upstream.Deny,
		MaxLinks: cfg.Upstream.MaxLinksPerIssue,
	}
	if len(policy.Owners) == 0 && src.Repo != "" {
		if owner, _, ok := strings.Cut(src.Repo, "/"); ok {
			policy.Owners = []string{owner}
		}
	}
	if policy.MaxLinks <= 0 {
		policy.MaxLinks = 5
	}
	maxWrites := *max
	if maxWrites <= 0 {
		maxWrites = cfg.Upstream.MaxPerRun
	}

	sourceAPI := github.NewClient(sourceToken)
	var targetAPI upstream.API
	if runMode == "file" {
		targetAPI = github.NewClient(upstreamToken)
	}

	res, err := upstream.File(context.Background(), spec, upstream.FileOptions{
		Source:      src,
		Mode:        runMode,
		Policy:      policy,
		MaxPerRun:   maxWrites,
		MaxPerDay:   cfg.Upstream.MaxPerDay,
		MaxRestarts: cfg.Upstream.MaxRestarts,
		DryRun:      *dryRun,
		Now:         time.Now().UTC(),
		Upstream:    targetAPI,
		SourceAPI:   sourceAPI,
		// Filing acts with a cross-repository token on a comment the source
		// repository wrote; only a bot-authored one may drive a write.
		TrustedTracking:  runMode == "file",
		DispatchWorkflow: cfg.Upstream.Poll.Workflow,
		DispatchRef:      cfg.Upstream.Poll.Ref,
		DispatchMode:     cfg.Upstream.Poll.Mode,
	})
	if err != nil {
		a.gh.Annotate("error", "upstream filing failed", err.Error())
		fmt.Fprintf(a.stderr, "opencode-ci upstream file: %v\n", err)
		return errorExit(err)
	}

	linksJSON, _ := json.Marshal(res.Links)
	outputs := map[string]string{
		"mode":     res.Mode,
		"filed":    fmt.Sprint(res.Filed),
		"updated":  fmt.Sprint(res.Updated),
		"proposed": fmt.Sprint(res.Proposed),
		"skipped":  fmt.Sprint(res.Skipped),
		"pending":  fmt.Sprint(pendingCount(res.Links)),
		"links":    string(linksJSON),
		"dry_run":  fmt.Sprint(*dryRun),
	}
	if err := a.gh.SetOutputs(outputs); err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream file: %v\n", err)
	}
	for _, e := range res.Errors {
		a.gh.Annotate("warning", "upstream link", e)
		fmt.Fprintf(a.stderr, "opencode-ci upstream file: %s\n", e)
	}
	_ = a.gh.AppendSummary(upstreamSummary(src, res))

	if *asJSON {
		out, _ := json.MarshalIndent(res, "", "  ")
		fmt.Fprintln(a.stdout, string(out))
	} else {
		fmt.Fprintf(a.stdout, "upstream %s: filed=%d updated=%d proposed=%d skipped=%d\n",
			src, res.Filed, res.Updated, res.Proposed, res.Skipped)
	}
	if len(res.Errors) > 0 {
		return 1
	}
	return 0
}

func (a *app) cmdUpstreamInit(args []string) int {
	fs := newFlagSet("upstream init", a.stderr)
	repo := fs.String("repo", "", "repository (default: GITHUB_REPOSITORY)")
	dryRun := fs.Bool("dry-run", false, "print planned labels, write nothing")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	target := *repo
	if target == "" {
		target = os.Getenv("GITHUB_REPOSITORY")
	}
	if target == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream init: --repo or GITHUB_REPOSITORY is required")
		return 2
	}
	token := firstEnv("GH_TOKEN", "GITHUB_TOKEN")
	if token == "" && !*dryRun {
		fmt.Fprintln(a.stderr, "opencode-ci upstream init: GH_TOKEN or GITHUB_TOKEN is required")
		return 3
	}
	a.gh.Mask(token)
	client := github.NewClient(token)
	ctx := context.Background()
	for _, def := range upstream.StateLabels {
		if *dryRun {
			fmt.Fprintf(a.stdout, "label %s (%s): %s\n", def.Name, def.Color, def.Description)
			continue
		}
		if err := client.CreateLabel(ctx, target, def.Name, def.Color, def.Description); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci upstream init: %s: %v\n", def.Name, err)
			return errorExit(err)
		}
		fmt.Fprintf(a.stdout, "ensured label %s\n", def.Name)
	}
	fmt.Fprint(a.stdout, `
Add this to .opencode-ci.json (defaults to propose):

  "upstream": {
    "enabled": true,
    "mode": "propose",
    "owners": ["`+repoOwner(target)+`"],
    "maxPerRun": 3,
    "maxPerDay": 5,
    "maxLinksPerIssue": 5,
    "maxRestarts": 3
  }

Repository secrets/variables for filing:
  gh secret set OPENCODE_CI_APP_PRIVATE_KEY < key.pem
  gh variable set OPENCODE_CI_APP_ID --body <app-id>
`)
	return 0
}

func (a *app) cmdUpstreamStatus(args []string) int {
	fs := newFlagSet("upstream status", a.stderr)
	issue := fs.Int("issue", 0, "source issue number")
	repo := fs.String("repo", "", "source repository (default: GITHUB_REPOSITORY)")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	target := *repo
	if target == "" {
		target = os.Getenv("GITHUB_REPOSITORY")
	}
	if target == "" || *issue <= 0 {
		fmt.Fprintln(a.stderr, "opencode-ci upstream status: --repo and --issue are required")
		return 2
	}
	token := firstEnv("GH_TOKEN", "GITHUB_TOKEN")
	if token == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream status: GH_TOKEN or GITHUB_TOKEN is required")
		return 3
	}
	client := github.NewClient(token)
	comments, err := client.ListComments(context.Background(), target, *issue, 1000)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream status: %v\n", err)
		return errorExit(err)
	}
	tr, _, err := upstream.ParseTracking(comments)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream status: %v\n", err)
		return 1
	}
	if *asJSON {
		out, _ := json.MarshalIndent(tr, "", "  ")
		fmt.Fprintln(a.stdout, string(out))
		return 0
	}
	if len(tr.Links) == 0 {
		fmt.Fprintln(a.stdout, "no upstream links")
		return 0
	}
	fmt.Fprintf(a.stdout, "attempts=%d maxRestarts=%d\n", tr.Attempts, tr.MaxRestarts)
	for _, l := range tr.Links {
		ref := l.Repo
		if l.Number > 0 {
			ref = fmt.Sprintf("%s#%d", l.Repo, l.Number)
		}
		fmt.Fprintf(a.stdout, "%-40s %-14s %s\n", ref, l.State, l.Key)
	}
	return 0
}

func upstreamSummary(src upstream.Source, res upstream.FileResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### Upstream links for %s\n\n", src)
	fmt.Fprintf(&b, "- filed: %d\n- updated: %d\n- proposed: %d\n- skipped: %d\n", res.Filed, res.Updated, res.Proposed, res.Skipped)
	if len(res.Errors) > 0 {
		b.WriteString("\n| Problem |\n|---|\n")
		for _, e := range res.Errors {
			fmt.Fprintf(&b, "| %s |\n", strings.ReplaceAll(e, "|", "\\|"))
		}
	}
	return b.String()
}

func pendingCount(links []upstream.TrackedLink) int {
	n := 0
	for _, l := range links {
		if l.State == upstream.StatePending || l.State == upstream.StateTransferred {
			n++
		}
	}
	return n
}

func repoOwner(repo string) string {
	owner, _, _ := strings.Cut(repo, "/")
	return owner
}

func firstEnv(names ...string) string {
	for _, n := range names {
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v
		}
	}
	return ""
}

func issueFromEvent() int {
	path := os.Getenv("GITHUB_EVENT_PATH")
	if path == "" {
		return 0
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	var event struct {
		Issue struct {
			Number int `json:"number"`
		} `json:"issue"`
	}
	if json.Unmarshal(data, &event) != nil {
		return 0
	}
	return event.Issue.Number
}

// pollTokens resolves the source and upstream credentials. A missing App token
// falls back to the source token: reading a public upstream issue and
// dispatching a workflow in this same repository both work with GITHUB_TOKEN
// plus `actions: write`, so a watcher is usable before any App is installed.
func pollTokens(upstreamEnv string) (source, upstream string, fellBack bool) {
	source = firstEnv("GH_TOKEN", "GITHUB_TOKEN")
	upstream = strings.TrimSpace(upstreamEnv)
	if upstream == "" {
		upstream = source
		fellBack = true
	}
	return source, upstream, fellBack
}

func errorExit(err error) int {
	var api *github.APIError
	if errors.As(err, &api) {
		switch api.Status {
		case 401, 403:
			return 3
		case 404, 410, 422:
			return 4
		}
	}
	return 1
}

// cmdUpstreamSweep files proposals recorded by repositories that have no
// cross-repository credential. It runs where the App token lives.
func (a *app) cmdUpstreamSweep(args []string) int {
	fs := newFlagSet("upstream sweep", a.stderr)
	configPath := fs.String("config", "", "config file path")
	owner := fs.String("owner", "", "owner whose repositories to scan (default: GITHUB_REPOSITORY_OWNER or config)")
	label := fs.String("label", "upstream:proposal", "source label marking a proposal")
	maxIssues := fs.Int("max", 0, "max source issues per pass (default from config)")
	tokenEnv := fs.String("token-env", "UPSTREAM_TOKEN", "env var holding the App installation token")
	dryRun := fs.Bool("dry-run", false, "report what would be filed, write nothing")
	asJSON := fs.Bool("json", false, "print JSON")
	var repos stringList
	fs.Var(&repos, "repo", "restrict to this owner/name (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream sweep: %v\n", err)
		return 1
	}
	// The sweep writes to *other* repositories, so the App token is the one that
	// matters; the source token is only a fallback for same-owner public repos.
	_, token, fellBack := pollTokens(os.Getenv(*tokenEnv))
	if token == "" {
		fmt.Fprintf(a.stderr, "opencode-ci upstream sweep: GH_TOKEN and %s are required\n", *tokenEnv)
		return 3
	}
	if fellBack {
		a.log.Warn("no App token; sweeping with GITHUB_TOKEN (same-owner public repositories only)",
			"token_env", *tokenEnv)
	}
	a.gh.Mask(token)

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
		fmt.Fprintln(a.stderr, "opencode-ci upstream sweep: --owner, GITHUB_REPOSITORY_OWNER, or upstream.owners is required")
		return 2
	}

	client := github.NewClient(token)
	res, err := upstream.Sweep(context.Background(), upstream.SweepOptions{
		Owner:            scanOwner,
		Repos:            repos,
		Label:            *label,
		MaxIssues:        *maxIssues,
		MaxPerRun:        cfg.Upstream.MaxPerRun,
		MaxPerDay:        cfg.Upstream.MaxPerDay,
		MaxRestarts:      cfg.Upstream.MaxRestarts,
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
		fmt.Fprintf(a.stderr, "opencode-ci upstream sweep: %v\n", err)
		return errorExit(err)
	}
	out := map[string]any{
		"scanned":  res.Scanned,
		"filed":    res.Filed,
		"updated":  res.Updated,
		"proposed": res.Proposed,
		"skipped":  res.Skipped,
		"errors":   res.Errors,
	}
	if *asJSON {
		_ = writeJSON(a.stdout, out)
	} else {
		fmt.Fprintf(a.stderr, "upstream sweep: scanned=%d filed=%d updated=%d proposed=%d skipped=%d\n",
			res.Scanned, res.Filed, res.Updated, res.Proposed, res.Skipped)
	}
	for _, e := range res.Errors {
		a.log.Warn("sweep", "error", e)
	}
	_ = a.gh.SetOutputs(map[string]string{
		"filed":    strconv.Itoa(res.Filed),
		"scanned":  strconv.Itoa(res.Scanned),
		"proposed": strconv.Itoa(res.Proposed),
	})
	if len(res.Errors) > 0 && res.Filed == 0 {
		return 1
	}
	return 0
}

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
	a.gh.Mask(sourceToken)
	a.gh.Mask(upstreamToken)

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
	a.gh.Mask(localToken)
	a.gh.Mask(downstreamToken)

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
	a.gh.Mask(token)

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
	data, err := os.ReadFile(path)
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
	a.gh.Mask(token)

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

func (a *app) cmdUpstreamDoctor(args []string) int {
	fs := newFlagSet("upstream doctor", a.stderr)
	configPath := fs.String("config", "", "config file path")
	repo := fs.String("repo", "", "source repository (default: GITHUB_REPOSITORY)")
	tokenEnv := fs.String("token-env", "UPSTREAM_TOKEN", "env var holding the App installation token")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream doctor: %v\n", err)
		return 1
	}
	sourceRepo := *repo
	if sourceRepo == "" {
		sourceRepo = os.Getenv("GITHUB_REPOSITORY")
	}
	type check struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Detail string `json:"detail"`
	}
	var checks []check
	add := func(name, status, detail string) { checks = append(checks, check{name, status, detail}) }
	if sourceRepo == "" {
		add("source repository", "fail", "set --repo or GITHUB_REPOSITORY")
	} else {
		add("source repository", "pass", sourceRepo)
	}
	mode := cfg.Upstream.Mode
	if mode == "" {
		mode = "propose"
	}
	if mode == "file" && !cfg.Upstream.Enabled {
		add("config", "fail", "mode=file requires upstream.enabled=true")
	} else {
		add("config", "pass", fmt.Sprintf("enabled=%v mode=%s", cfg.Upstream.Enabled, mode))
	}

	sourceToken := firstEnv("GH_TOKEN", "GITHUB_TOKEN")
	upstreamToken := os.Getenv(*tokenEnv)
	if sourceToken == "" {
		add("source token", "fail", "GH_TOKEN or GITHUB_TOKEN is missing")
	} else {
		add("source token", "pass", "present")
	}
	if upstreamToken == "" {
		add("upstream token", "fail", *tokenEnv+" is missing")
	} else {
		add("upstream token", "pass", "present")
	}

	policy := upstream.Policy{Owners: cfg.Upstream.Owners, Repos: cfg.Upstream.Repos, Deny: cfg.Upstream.Deny, MaxLinks: cfg.Upstream.MaxLinksPerIssue}
	if len(policy.Owners) == 0 && sourceRepo != "" {
		policy.Owners = []string{repoOwner(sourceRepo)}
	}
	if upstreamToken != "" {
		client := github.NewClient(upstreamToken)
		repos, ierr := client.InstallationRepos(context.Background())
		if ierr != nil {
			add("app installation", "warn", "cannot list installation repositories (a PAT cannot); "+ierr.Error())
		} else {
			explicit := map[string]bool{}
			for _, r := range cfg.Upstream.Repos {
				if !strings.Contains(r, "*") {
					explicit[strings.ToLower(r)] = true
				}
			}
			usable, skipped := 0, 0
			for _, r := range repos {
				if !policy.Allows(r.FullName) {
					continue
				}
				info, gerr := client.GetRepo(context.Background(), r.FullName)
				if gerr != nil {
					// Visibility noise on a broad owner pattern is not a
					// configuration failure; only explicit targets are.
					if explicit[strings.ToLower(r.FullName)] {
						add("repo "+r.FullName, "fail", gerr.Error())
					} else {
						skipped++
					}
					continue
				}
				if info.Archived || !info.HasIssues {
					reason := "issues disabled"
					if info.Archived {
						reason = "archived"
					}
					if explicit[strings.ToLower(r.FullName)] || strings.EqualFold(r.FullName, sourceRepo) {
						add("repo "+r.FullName, "fail", reason)
					} else {
						skipped++
					}
					continue
				}
				usable++
			}
			if usable == 0 {
				add("allowlist coverage", "fail", "no installed repository matches owners/repos")
			} else {
				add("allowlist coverage", "pass", fmt.Sprintf("%d usable repository(ies), %d skipped (issues disabled/archived)", usable, skipped))
			}
		}
	}

	if sourceToken != "" && sourceRepo != "" {
		client := github.NewClient(sourceToken)
		labels, lerr := client.ListLabels(context.Background(), sourceRepo)
		if lerr != nil {
			add("labels", "fail", lerr.Error())
		} else {
			have := map[string]bool{}
			for _, l := range labels {
				have[l.Name] = true
			}
			var missing []string
			for _, def := range upstream.StateLabels {
				if !have[def.Name] {
					missing = append(missing, def.Name)
				}
			}
			if len(missing) > 0 {
				add("labels", "fail", "missing: "+strings.Join(missing, ", ")+" (run upstream init)")
			} else {
				add("labels", "pass", "all present")
			}
		}
		wf := cfg.Upstream.Poll.Workflow
		if wf == "" {
			wf = "opencode-ci.yml"
		}
		if _, werr := client.GetWorkflow(context.Background(), sourceRepo, wf); werr != nil {
			add("dispatch workflow", "fail", wf+": "+werr.Error())
		} else {
			add("dispatch workflow", "pass", wf)
		}
	}

	failed := false
	for _, c := range checks {
		if c.Status == "fail" {
			failed = true
		}
	}
	if *asJSON {
		out, _ := json.MarshalIndent(checks, "", "  ")
		fmt.Fprintln(a.stdout, string(out))
	} else {
		for _, c := range checks {
			fmt.Fprintf(a.stdout, "%-8s %-22s %s\n", strings.ToUpper(c.Status), c.Name, c.Detail)
		}
	}
	if failed {
		return 4
	}
	return 0
}
