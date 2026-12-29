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

// eventPayload extracts the repo-connect envelope data and source from a
// GitHub repository_dispatch event file, or accepts a raw data object.
func eventPayload(path, wantTopic string) (source string, data []byte, err error) {
	if path == "" {
		path = os.Getenv("GITHUB_EVENT_PATH")
	}
	if path == "" {
		return "", nil, fmt.Errorf("event file is required (--event or GITHUB_EVENT_PATH)")
	}
	raw, err := readFileLimited(path, maxEventBytes)
	if err != nil {
		return "", nil, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return "", nil, fmt.Errorf("parse event: %w", err)
	}
	cp, hasPayload := top["client_payload"]
	if !hasPayload {
		return "", raw, nil
	}
	var env struct {
		Topic  string          `json:"topic"`
		Source string          `json:"source"`
		Data   json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(cp, &env); err != nil {
		return "", nil, fmt.Errorf("parse client_payload: %w", err)
	}
	if wantTopic != "" && env.Topic != "" && env.Topic != wantTopic {
		return "", nil, fmt.Errorf("unexpected event topic %q (want %s)", env.Topic, wantTopic)
	}
	data = []byte(env.Data)
	if len(data) == 0 || string(data) == "null" {
		data = []byte("{}")
	}
	return env.Source, data, nil
}

func (a *app) cmdUpstreamReceive(args []string) int {
	fs := newFlagSet("upstream receive", a.stderr)
	configPath := fs.String("config", "", "config file path")
	eventPath := fs.String("event", "", "event JSON path (default: GITHUB_EVENT_PATH)")
	repo := fs.String("repo", "", "local source repository (default: GITHUB_REPOSITORY)")
	maxIssues := fs.Int("max", 0, "max source issues scanned per label")
	dispatchWorkflow := fs.String("dispatch-workflow", "", "workflow file to dispatch when a link resolves")
	dispatchRef := fs.String("dispatch-ref", "", "ref to dispatch (default: config)")
	dispatchMode := fs.String("dispatch-mode", "", "mode input for the restarted run")
	dryRun := fs.Bool("dry-run", false, "report only; write nothing and dispatch nothing")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream receive: %v\n", err)
		return 1
	}
	sourceRepo := *repo
	if sourceRepo == "" {
		sourceRepo = os.Getenv("GITHUB_REPOSITORY")
	}
	if sourceRepo == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream receive: --repo or GITHUB_REPOSITORY is required")
		return 2
	}
	_, data, err := eventPayload(*eventPath, "upstream.issue.changed")
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream receive: %v\n", err)
		return 2
	}
	event, err := upstream.ParseIssueChanged(data)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream receive: %v\n", err)
		return 2
	}
	token := firstEnv("GH_TOKEN", "GITHUB_TOKEN")
	if token == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream receive: GH_TOKEN or GITHUB_TOKEN is required")
		return 3
	}
	a.registerSecret(token)
	client := github.NewClient(token)

	workflow := *dispatchWorkflow
	if workflow == "" {
		workflow = cfg.Upstream.Poll.Workflow
	}
	if workflow == "" {
		workflow = "opencode-ci.yml"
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
	dispatch := func(ctx context.Context, source upstream.Source, link upstream.TrackedLink, state string) error {
		return client.DispatchWorkflow(ctx, source.Repo, workflow, ref, map[string]string{
			"task":         "issue-fix",
			"issue-number": strconv.Itoa(source.Issue),
			"mode":         mode,
			"upstream":     state + ":" + link.Repository(),
		})
	}
	limit := *maxIssues
	if limit <= 0 {
		limit = cfg.Upstream.Poll.MaxLinks
	}
	res, err := upstream.Receive(context.Background(), upstream.ReceiveOptions{
		SourceRepo:  sourceRepo,
		Event:       event,
		MaxIssues:   limit,
		MaxRestarts: cfg.Upstream.MaxRestarts,
		DryRun:      *dryRun,
		Search:      client,
		SourceAPI:   client,
		Dispatch:    dispatch,
	})
	if err != nil {
		a.gh.Annotate("error", "upstream receive failed", err.Error())
		fmt.Fprintf(a.stderr, "opencode-ci upstream receive: %v\n", err)
		return errorExit(err)
	}
	_ = a.gh.SetOutputs(map[string]string{
		"state":       res.State,
		"scanned":     fmt.Sprint(res.Scanned),
		"resolved":    fmt.Sprint(res.Resolved),
		"wontfix":     fmt.Sprint(res.Wontfix),
		"reopened":    fmt.Sprint(res.Reopened),
		"needs_human": fmt.Sprint(res.NeedsHuman),
		"restarted":   fmt.Sprint(res.Restarted),
		"skipped":     fmt.Sprint(res.Skipped),
		"dry_run":     fmt.Sprint(*dryRun),
	})
	for _, e := range res.Errors {
		a.gh.Annotate("warning", "upstream receive", e)
		fmt.Fprintf(a.stderr, "opencode-ci upstream receive: %s\n", e)
	}
	_ = a.gh.AppendSummary(fmt.Sprintf("### Upstream receive\n\n- state: %s\n- scanned: %d\n- resolved: %d\n- wontfix: %d\n- reopened: %d\n- needs-human: %d\n- restarted: %d\n- skipped: %d\n",
		res.State, res.Scanned, res.Resolved, res.Wontfix, res.Reopened, res.NeedsHuman, res.Restarted, res.Skipped))
	if *asJSON {
		if err := writeJSON(a.stdout, res); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci upstream receive: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprintf(a.stdout, "upstream receive: state=%s scanned=%d resolved=%d wontfix=%d reopened=%d needs-human=%d restarted=%d skipped=%d\n",
			res.State, res.Scanned, res.Resolved, res.Wontfix, res.Reopened, res.NeedsHuman, res.Restarted, res.Skipped)
	}
	if len(res.Errors) > 0 {
		return 1
	}
	return 0
}

func (a *app) cmdUpstreamDigestReceive(args []string) int {
	fs := newFlagSet("upstream digest receive", a.stderr)
	eventPath := fs.String("event", "", "event JSON path (default: GITHUB_EVENT_PATH)")
	repo := fs.String("repo", "", "local subscriber repository (default: GITHUB_REPOSITORY)")
	upstreamOverride := fs.String("upstream", "", "upstream repository override (default: envelope source)")
	tag := fs.String("tag", "", "release tag override")
	sha := fs.String("sha", "", "commit SHA override")
	url := fs.String("url", "", "release URL override")
	title := fs.String("title", "", "update title override")
	summary := fs.String("summary", "", "update summary override")
	dryRun := fs.Bool("dry-run", false, "report only; write nothing")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	sourceRepo := *repo
	if sourceRepo == "" {
		sourceRepo = os.Getenv("GITHUB_REPOSITORY")
	}
	if sourceRepo == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream digest receive: --repo or GITHUB_REPOSITORY is required")
		return 2
	}
	var envelopeSource string
	var data []byte
	var err error
	// Manual replay with flags can supply the event without a file.
	if *eventPath != "" || os.Getenv("GITHUB_EVENT_PATH") != "" {
		envelopeSource, data, err = eventPayload(*eventPath, "repo.released")
		if err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci upstream digest receive: %v\n", err)
			return 2
		}
	}
	if len(data) == 0 && *tag == "" && *sha == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream digest receive: event file is required (--event or GITHUB_EVENT_PATH), or supply --tag/--sha")
		return 2
	}
	var event upstream.ReleaseEvent
	if len(data) > 0 {
		event, err = upstream.ParseReleaseEvent(data)
		if err != nil {
			if *tag == "" && *sha == "" {
				fmt.Fprintf(a.stderr, "opencode-ci upstream digest receive: %v\n", err)
				return 2
			}
			event = upstream.ReleaseEvent{}
		}
	}
	if *tag != "" {
		event.Tag = *tag
	}
	if *sha != "" {
		event.SHA = *sha
	}
	if *url != "" {
		event.URL = *url
	}
	if *title != "" {
		event.Title = *title
	}
	if *summary != "" {
		event.Summary = *summary
	}
	if err := event.Validate(); err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream digest receive: %v\n", err)
		return 2
	}
	upstreamRepo := strings.TrimSpace(*upstreamOverride)
	if upstreamRepo == "" {
		upstreamRepo = envelopeSource
	}
	if upstreamRepo == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream digest receive: event source or --upstream is required")
		return 2
	}
	token := firstEnv("GH_TOKEN", "GITHUB_TOKEN")
	if token == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream digest receive: GH_TOKEN or GITHUB_TOKEN is required")
		return 3
	}
	a.registerSecret(token)
	res, err := upstream.DigestReceive(context.Background(), upstream.DigestOptions{
		SourceRepo:   sourceRepo,
		UpstreamRepo: upstreamRepo,
		Event:        event,
		DryRun:       *dryRun,
		API:          github.NewClient(token),
	})
	if err != nil {
		a.gh.Annotate("error", "upstream digest receive failed", err.Error())
		fmt.Fprintf(a.stderr, "opencode-ci upstream digest receive: %v\n", err)
		return errorExit(err)
	}
	_ = a.gh.SetOutputs(map[string]string{
		"digests_created": fmt.Sprint(res.DigestsCreated),
		"posted":          fmt.Sprint(res.Posted),
		"skipped":         fmt.Sprint(res.Skipped),
		"dry_run":         fmt.Sprint(*dryRun),
	})
	for _, e := range res.Errors {
		a.gh.Annotate("warning", "upstream digest receive", e)
		fmt.Fprintf(a.stderr, "opencode-ci upstream digest receive: %s\n", e)
	}
	_ = a.gh.AppendSummary(fmt.Sprintf("### Upstream digest receive\n\n- digest created: %d\n- posted: %d\n- skipped: %d\n",
		res.DigestsCreated, res.Posted, res.Skipped))
	if *asJSON {
		if err := writeJSON(a.stdout, res); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci upstream digest receive: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprintf(a.stdout, "upstream digest receive: digests-created=%d posted=%d skipped=%d\n",
			res.DigestsCreated, res.Posted, res.Skipped)
	}
	if len(res.Errors) > 0 && res.Posted == 0 {
		return 1
	}
	return 0
}
