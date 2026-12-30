// Package cli implements the opencode-ci command line.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/config"
	"github.com/Cairnstew-Projects/opencode-ci/internal/gate"
	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/logx"
	"github.com/Cairnstew-Projects/opencode-ci/internal/prompt"
	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
	"github.com/Cairnstew-Projects/opencode-ci/internal/version"
)

// Run is the process entry point. It returns a process exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	a := &app{
		stdout: stdout,
		stderr: stderr,
		log:    logx.New(logx.Options{Out: stderr}),
		gh:     github.NewFromEnv(stdout),
	}
	if len(args) == 0 {
		a.printUsage()
		return 0
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "usage":
		return a.cmdUsage(rest)
	case "gate":
		return a.cmdGate(rest)
	case "run":
		return a.cmdRun(rest)
	case "report":
		return a.cmdReport(rest)
	case "prompt":
		return a.cmdPrompt(rest)
	case "upstream":
		return a.cmdUpstream(rest)
	case "failures":
		return a.cmdFailures(rest)
	case "autofix":
		return a.cmdAutofix(rest)
	case "schedule":
		return a.cmdSchedule(rest)
	case "slop":
		return a.cmdSlop(rest)
	case "smartci":
		return a.cmdSmartci(rest)
	case "network":
		return a.cmdNetwork(rest)
	case "config":
		return a.cmdConfig(rest)
	case "version", "--version", "-v":
		return a.cmdVersion()
	case "help", "--help", "-h":
		a.printUsage()
		return 0
	default:
		fmt.Fprintf(stderr, "opencode-ci: unknown command %q\n\n", cmd)
		a.printUsage()
		return 2
	}
}

type app struct {
	stdout io.Writer
	stderr io.Writer
	log    *logx.Logger
	gh     *github.Env
}

// registerSecret adds a credential to both log redaction and the Actions mask
// list so every command that reads a token gets the same protection.
func (a *app) registerSecret(value string) {
	if strings.TrimSpace(value) == "" {
		return
	}
	a.gh.Mask(value)
	a.log.AddSecret(value)
}

func (a *app) printUsage() {
	fmt.Fprint(a.stdout, `opencode-ci — budget-aware headless OpenCode for CI

Usage:
  opencode-ci <command> [options]

Commands:
  usage     Query OpenCode Go usage (table or JSON)
  gate      Evaluate usage against the policy; emits CI outputs and exit codes
  run       Gate, select a model, run opencode headlessly, and record artifacts
  report    Summarise a run's NDJSON event stream
  prompt    List, scaffold, render, or lint prompt templates
  upstream  Validate, file, and track cross-repository issue reports
  failures  Report recent failed Actions runs; file deduplicated issues
  autofix   Bound automatic issue fixes (attempt caps, breaker, merge outcomes)
  schedule  Plan explicit schedule groups and extensions
  slop      Scan for deterministic AI-slop patterns (no model spend)
  network   Status-check every repository on the network with deterministic checkers
  config    Print the effective configuration
  version   Print version information

Run "opencode-ci <command> -h" for command options.

Exit codes:
  0   allow
  10  warn (only when --fail-on-warn / --exit-on warn is set)
  20  blocked by the gate or model chain
  21  post-run budget delta exceeded
  30  usage unavailable and gate.onUsageError = block
  124 opencode timed out
`)
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// splitLeadingConfig consumes --config flags before a subcommand. The
// composite action passes --config before the subcommand, while dispatchers
// also accept the flag after it.
func splitLeadingConfig(args []string) (string, []string, error) {
	path := ""
	for len(args) > 0 {
		arg := args[0]
		switch {
		case arg == "--config":
			if len(args) < 2 {
				return "", nil, errors.New("--config requires a path")
			}
			path = args[1]
			args = args[2:]
		case strings.HasPrefix(arg, "--config="):
			path = strings.TrimPrefix(arg, "--config=")
			args = args[1:]
		default:
			return path, args, nil
		}
	}
	return path, args, nil
}

// withConfig restores a leading --config so a subcommand's own FlagSet can
// parse and validate it like its local --config flag.
func withConfig(path string, args []string) []string {
	if path == "" {
		return args
	}
	out := make([]string, 0, len(args)+2)
	out = append(out, "--config", path)
	return append(out, args...)
}

type boolFlag interface{ IsBoolFlag() bool }

// parseInterspersed parses flags that may appear before or after positional
// arguments. Go's flag package stops at the first positional; commands that
// take a name or path plus flags accept both orders.
func parseInterspersed(fs *flag.FlagSet, args []string) error {
	return fs.Parse(reorderFlags(fs, args))
}

func reorderFlags(fs *flag.FlagSet, args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if a == "-" || !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
			continue
		}
		flags = append(flags, a)
		name := strings.TrimLeft(a, "-")
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			continue
		}
		f := fs.Lookup(name)
		if f == nil {
			continue
		}
		if b, ok := f.Value.(boolFlag); ok && b.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			flags = append(flags, args[i+1])
			i++
		}
	}
	return append(flags, pos...)
}

func (a *app) loadConfig(path string) (config.Config, error) {
	return config.Load(path)
}

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// usageOptions are shared by `usage`, `gate`, and `run`.
type usageOptions struct {
	key       string
	keyFile   string
	keyEnv    string
	apiURL    string
	timeout   time.Duration
	usageFile string
	offline   bool
	cache     string
}

func (o *usageOptions) register(fs *flag.FlagSet) {
	fs.StringVar(&o.key, "key", "", "OpenCode API key (prefer a key file or env var in CI)")
	fs.StringVar(&o.keyFile, "key-file", "", "file containing the API key")
	fs.StringVar(&o.keyEnv, "key-env", "", "comma-separated env var names to try")
	fs.StringVar(&o.apiURL, "api-url", "", "usage endpoint (default from config)")
	fs.DurationVar(&o.timeout, "http-timeout", 20*time.Second, "HTTP timeout for the usage API")
	fs.StringVar(&o.usageFile, "usage-file", "", "read a usage snapshot from this JSON file instead of the API")
	fs.BoolVar(&o.offline, "offline", false, "use the cached usage snapshot; never call the API")
	fs.StringVar(&o.cache, "cache", "", "usage cache path (default $XDG_CACHE_HOME/opencode/go-usage.json)")
}

// usageResult carries the snapshot plus the resolved key (when one was read)
// so `run` can reuse it for auth.json without resolving twice.
type usageResult struct {
	snap   *usage.Snapshot
	key    string
	source string
}

func (a *app) loadUsage(ctx context.Context, cfg config.Config, o usageOptions) (usageResult, error) {
	cache := o.cache
	if cache == "" {
		cache = defaultUsageCache()
	}
	if o.usageFile != "" {
		s, err := usage.Load(o.usageFile)
		return usageResult{snap: s}, err
	}
	if o.offline {
		s, err := usage.Load(cache)
		return usageResult{snap: s, source: "cache"}, err
	}

	envNames := cfg.KeyEnv
	if o.keyEnv != "" {
		envNames = splitCSV(o.keyEnv)
	}
	key, source, err := usage.ResolveKey(o.key, o.keyFile, envNames, "")
	if err != nil {
		return usageResult{}, err
	}
	a.registerSecret(key)

	apiURL := o.apiURL
	if apiURL == "" {
		apiURL = cfg.APIURL
	}
	client := usage.NewClient(apiURL, key, o.timeout)
	s, err := client.Fetch(ctx)
	if err != nil {
		return usageResult{key: key, source: source}, err
	}
	if o.cache != "" || defaultUsageCache() != "" {
		if werr := usage.Write(cache, s); werr != nil {
			a.log.Warn("could not write usage cache", "path", cache, "error", werr.Error())
		}
	}
	return usageResult{snap: s, key: key, source: source}, nil
}

func defaultUsageCache() string {
	if xdg := os.Getenv("XDG_CACHE_HOME"); xdg != "" {
		return filepath.Join(xdg, "opencode", "go-usage.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".cache", "opencode", "go-usage.json")
}

func splitCSV(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (a *app) cmdVersion() int {
	v, c, d := version.Info()
	fmt.Fprintf(a.stdout, "opencode-ci %s (commit %s, built %s)\n", v, c, d)
	return 0
}

func (a *app) cmdConfig(args []string) int {
	fs := newFlagSet("config", a.stderr)
	path := fs.String("config", "", "config file path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(*path)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci config: %v\n", err)
		return 1
	}
	data, err := cfg.Marshal()
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci config: %v\n", err)
		return 1
	}
	fmt.Fprintf(a.stdout, "%s\n", data)
	if cfg.Source != "" {
		fmt.Fprintf(a.stderr, "opencode-ci: config source: %s\n", cfg.Source)
	} else {
		fmt.Fprintln(a.stderr, "opencode-ci: config source: built-in defaults")
	}
	return 0
}

// parseVars parses repeated key=value flags.
func parseVars(pairs []string) (map[string]string, error) {
	out := map[string]string{}
	for _, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("invalid --var %q (want key=value)", p)
		}
		out[k] = v
	}
	return out, nil
}

// promptRenderOptions builds the inputs shared by `run` and `prompt render`:
// variables, repository context, and an optional diff. Reads are bounded by the
// same byte budget Render uses for truncation, so a large file cannot allocate
// without limit before it is shortened. A context file that does not exist is
// reported through warn and skipped: caller repositories share context lists
// across repos and a single optional doc must not fail the whole run.
func promptRenderOptions(vars map[string]string, contexts stringList, diffPath string, maxContextBytes int, noPreamble bool, warn func(string)) (prompt.RenderOptions, error) {
	if maxContextBytes <= 0 {
		return prompt.RenderOptions{}, errors.New("max-context-bytes must be > 0")
	}
	ctxFiles := make([]prompt.ContextFile, 0, len(contexts))
	for _, path := range contexts {
		data, rerr := readFileLimited(path, maxContextBytes)
		if rerr != nil {
			if errors.Is(rerr, os.ErrNotExist) {
				if warn != nil {
					warn(path)
				}
				continue
			}
			return prompt.RenderOptions{}, fmt.Errorf("read context %s: %w", path, rerr)
		}
		ctxFiles = append(ctxFiles, prompt.ContextFile{Path: path, Content: string(data)})
	}
	diff, err := readDiffLimited(diffPath, maxContextBytes)
	if err != nil {
		return prompt.RenderOptions{}, err
	}
	return prompt.RenderOptions{
		Vars:            vars,
		Context:         ctxFiles,
		Diff:            diff,
		MaxContextBytes: maxContextBytes,
		NoPreamble:      noPreamble,
		Now:             nowUTC(),
	}, nil
}

func readDiffLimited(path string, max int) (string, error) {
	switch path {
	case "":
		return "", nil
	case "-":
		data, err := readAllLimited(os.Stdin, max)
		if err != nil {
			return "", fmt.Errorf("read diff from stdin: %w", err)
		}
		return string(data), nil
	default:
		data, err := readFileLimited(path, max)
		if err != nil {
			return "", fmt.Errorf("read diff %s: %w", path, err)
		}
		return string(data), nil
	}
}

func readFileLimited(path string, max int) ([]byte, error) {
	return safeio.ReadFileUpTo(path, int64(max))
}

func readAllLimited(r io.Reader, max int) ([]byte, error) {
	return safeio.ReadUpTo(r, int64(max))
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func firstReason(res gate.Result) string {
	for _, r := range res.Reasons {
		if r.Level == gate.LevelBlock || r.Level == gate.LevelWarn {
			return r.Message
		}
	}
	return ""
}

var errNoPrompt = errors.New("no prompt supplied (use --prompt, --prompt-file, or --prompt-template)")

func nowUTC() time.Time { return time.Now().UTC() }

func exitOnErr(err error, stderr io.Writer) int {
	if err != nil {
		fmt.Fprintf(stderr, "opencode-ci: %v\n", err)
		return 1
	}
	return 0
}

func writeText(path, content string) error {
	return safeio.WriteFileAtomic(path, []byte(content), 0o755, 0o644)
}
