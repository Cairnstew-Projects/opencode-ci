package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

const (
	maxSpecBytes  = 32 * 1024
	maxEventBytes = 1 << 20
)

func (a *app) cmdUpstream(args []string) int {
	configPath, rest, err := splitLeadingConfig(args)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream: %v\n", err)
		return 2
	}
	args = rest
	if len(args) == 0 {
		fmt.Fprint(a.stderr, "opencode-ci upstream: want file|init|status|poll|receive|digest|sweep|doctor\n")
		return 2
	}
	switch args[0] {
	case "file":
		return a.cmdUpstreamFile(withConfig(configPath, args[1:]))
	case "init":
		return a.cmdUpstreamInit(args[1:])
	case "status":
		return a.cmdUpstreamStatus(args[1:])
	case "poll":
		return a.cmdUpstreamPoll(withConfig(configPath, args[1:]))
	case "receive":
		return a.cmdUpstreamReceive(withConfig(configPath, args[1:]))
	case "digest":
		if len(args) < 2 || args[1] != "receive" {
			fmt.Fprintln(a.stderr, "opencode-ci upstream digest: want receive")
			return 2
		}
		return a.cmdUpstreamDigestReceive(args[2:])
	case "doctor":
		return a.cmdUpstreamDoctor(withConfig(configPath, args[1:]))
	case "sweep":
		return a.cmdUpstreamSweep(withConfig(configPath, args[1:]))
	case "help", "-h", "--help":
		fmt.Fprint(a.stdout, `Usage:
  opencode-ci upstream file   --spec PATH --issue N [--mode propose|file]
  opencode-ci upstream init   [--repo OWNER/NAME]
  opencode-ci upstream status --issue N [--json]
  opencode-ci upstream poll   [--dry-run] [--json]
  opencode-ci upstream receive [--event PATH] [--repo OWNER/NAME] [--dry-run] [--json]
  opencode-ci upstream digest receive [--event PATH] [--repo OWNER/NAME] [--dry-run] [--json]
  opencode-ci upstream sweep  [--owner O] [--repo OWNER/NAME]... [--dry-run] [--json]
  opencode-ci upstream doctor [--json]
`)
		return 0
	default:
		fmt.Fprintf(a.stderr, "opencode-ci upstream: unknown subcommand %q\n", args[0])
		return 2
	}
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
	data, err := readFileLimited(path, maxEventBytes)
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
