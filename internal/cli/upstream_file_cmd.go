package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/upstream"
)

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

	specData, err := readFileLimited(*specPath, maxSpecBytes)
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
	a.registerSecret(sourceToken)
	a.registerSecret(upstreamToken)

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
		TrustedTracking: runMode == "file",
	})
	if err != nil {
		a.gh.Annotate("error", "upstream filing failed", err.Error())
		fmt.Fprintf(a.stderr, "opencode-ci upstream file: %v\n", err)
		return errorExit(err)
	}

	linksJSON, err := json.Marshal(res.Links)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream file: encode links: %v\n", err)
		return 1
	}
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
		if err := writeJSON(a.stdout, res); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci upstream file: %v\n", err)
			return 1
		}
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
	a.registerSecret(token)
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
	a.registerSecret(token)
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
		if err := writeJSON(a.stdout, tr); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci upstream status: %v\n", err)
			return 1
		}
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
			fmt.Fprintf(&b, "| %s |\n", escapeMD(e))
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
