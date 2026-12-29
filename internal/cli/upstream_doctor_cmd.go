package cli

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/upstream"
)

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
	a.registerSecret(sourceToken)
	a.registerSecret(upstreamToken)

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
		if err := writeJSON(a.stdout, checks); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci upstream doctor: %v\n", err)
			return 1
		}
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
