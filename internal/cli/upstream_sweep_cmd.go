package cli

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/upstream"
)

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
