package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/chain"
	"github.com/Cairnstew-Projects/opencode-ci/internal/config"
	"github.com/Cairnstew-Projects/opencode-ci/internal/gate"
	"github.com/Cairnstew-Projects/opencode-ci/internal/logx"
	"github.com/Cairnstew-Projects/opencode-ci/internal/prompt"
	"github.com/Cairnstew-Projects/opencode-ci/internal/runner"
	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

func (a *app) cmdRun(args []string) int {
	fs := newFlagSet("run", a.stderr)
	var uo usageOptions
	uo.register(fs)

	configPath := fs.String("config", "", "config file path")
	promptLiteral := fs.String("prompt", "", "prompt text (mutually exclusive with --prompt-file/--prompt-template)")
	promptFile := fs.String("prompt-file", "", "path to a prompt file")
	promptTemplate := fs.String("prompt-template", "", "built-in or file prompt template name")
	promptDir := fs.String("prompt-dir", "prompts", "directory searched for --prompt-template names")
	var vars stringList
	fs.Var(&vars, "var", "template variable key=value (repeatable)")
	var contexts stringList
	fs.Var(&contexts, "context", "file to inject as repository context (repeatable)")
	diffPath := fs.String("diff", "", "diff file to inject ('-' reads stdin)")
	maxContext := fs.Int("max-context-bytes", 0, "per-file context truncation limit (0 = config default)")
	noPreamble := fs.Bool("no-preamble", false, "do not prepend the CI preamble")

	model := fs.String("model", "", "explicit model (skips chain resolution)")
	agent := fs.String("agent", "", "agent name (default from config)")
	timeout := fs.Duration("timeout", 0, "wall-clock timeout (0 = config default)")
	artifactsDir := fs.String("artifacts-dir", "", "artifact directory (default from config)")
	opencodeBin := fs.String("opencode", "", "opencode binary (default from config)")
	authDir := fs.String("auth-dir", "", "opencode data dir for auth.json")
	noAuth := fs.Bool("no-auth", false, "do not write auth.json")
	noGate := fs.Bool("no-gate", false, "skip the pre-run usage gate")
	noLedger := fs.Bool("no-ledger", false, "do not append to the daily ledger")
	settle := fs.Duration("settle", 2*time.Second, "wait before the post-run usage fetch")
	runIDFlag := fs.String("run-id", "", "run id (default: UTC timestamp)")
	exitOn := fs.String("exit-on", "block", "pre-run gate action on block: block|never")
	failOnWarn := fs.Bool("fail-on-warn", false, "treat a pre-run warning as exit 10")
	noGitHub := fs.Bool("no-github", false, "do not write GITHUB_OUTPUT / step summary")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci run: %v\n", err)
		return 1
	}
	if *artifactsDir != "" {
		cfg.ArtifactsDir = *artifactsDir
	}
	if *agent != "" {
		cfg.Run.Agent = *agent
	}
	if *opencodeBin != "" {
		cfg.OpenCode.Binary = *opencodeBin
	}
	if *maxContext < 0 {
		fmt.Fprintf(a.stderr, "opencode-ci run: --max-context-bytes must be >= 0, got %d\n", *maxContext)
		return 2
	}
	if *maxContext > 0 {
		cfg.Run.MaxContextBytes = *maxContext
	}
	runTimeout := cfg.Timeout()
	if *timeout > 0 {
		runTimeout = *timeout
	}

	runID := *runIDFlag
	if runID == "" {
		runID = time.Now().UTC().Format("20060102T150405Z")
	}
	runID = sanitizeID(runID)
	runDir := filepath.Join(cfg.ArtifactsDir, "runs", runID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci run: create run dir: %v\n", err)
		return 1
	}
	a.log.Info("run started", "run_id", runID, "artifacts", runDir)

	warn := func(path string) {
		a.log.Warn("context file not found; skipping", "path", path)
		if !*noGitHub && a.gh.Enabled {
			a.gh.Annotate("warning", "opencode-ci context", "context file not found; skipping: "+path)
		}
	}
	promptText, tmpl, err := a.assemblePrompt(cfg, *promptLiteral, *promptFile, *promptTemplate, *promptDir, vars, contexts, *diffPath, *noPreamble, warn)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci run: %v\n", err)
		return 1
	}
	if tmpl.Agent != "" && *agent == "" {
		cfg.Run.Agent = tmpl.Agent
	}
	if tmpl.Model != "" && *model == "" {
		*model = tmpl.Model
	}

	// ── pre-run gate ────────────────────────────────────────────────────────
	// The usage snapshot is also the input to chain resolution, so fetch it
	// when a chain will choose the model even if --no-gate disabled the gate.
	needChain := *model == "" && cfg.Run.Model == ""
	var before *usage.Snapshot
	var usageRes usageResult
	var usageErr error
	if !*noGate || needChain {
		ctx, cancel := context.WithTimeout(context.Background(), uo.timeout+5*time.Second)
		usageRes, usageErr = a.loadUsage(ctx, cfg, uo)
		cancel()
		if usageErr != nil {
			a.log.Warn("usage unavailable; applying onUsageError policy", "error", usageErr.Error())
		}
		before = usageRes.snap
	}
	if !*noGate {
		ledger, lerr := gate.ReadLedger(cfg.Gate.Daily.Ledger)
		if lerr != nil {
			a.log.Warn("ledger unreadable; daily cap disabled for this check", "error", lerr.Error())
		}
		gateRes := gate.Evaluate(cfg.Gate, before, usageErr, nowUTC(), ledger)
		if gerr := writeJSONFile(filepath.Join(runDir, "gate.json"), gateRes); gerr != nil {
			a.log.Warn("could not write gate.json", "error", gerr.Error())
		}
		if !*noGitHub && a.gh.Enabled {
			_ = a.gh.SetOutputs(gateOutputs(gateRes))
			_ = a.gh.AppendSummary(gateSummary(gateRes))
		}
		if gateRes.Decision == gate.DecisionBlock {
			if !*noGitHub {
				a.gh.Annotate("error", "opencode-ci gate", firstReason(gateRes))
			}
			a.log.Error("gate blocked the run", "reason", firstReason(gateRes))
			if strings.ToLower(*exitOn) == "never" {
				a.log.Warn("exit-on=never: continuing despite blocked gate")
				before = nil // do not treat a blocked snapshot as a trustworthy baseline
			} else {
				// Preserve the gate's distinction between a budget block (20)
				// and unavailable usage with onUsageError=block (30).
				code := gate.ExitCode(gateRes, false)
				if code == 0 {
					code = 20
				}
				return code
			}
		}
		if gateRes.Decision == gate.DecisionWarn {
			if !*noGitHub {
				a.gh.Annotate("warning", "opencode-ci gate", firstReason(gateRes))
			}
			a.log.Warn("gate warning", "reason", firstReason(gateRes))
			if *failOnWarn {
				return 10
			}
		}
	}

	// ── model selection ─────────────────────────────────────────────────────
	selectedModel := *model
	degraded := false
	if selectedModel == "" {
		selectedModel = cfg.Run.Model
	}
	if selectedModel == "" {
		entries, chainName := cfg.ChainFor(cfg.Run.Agent)
		if len(entries) > 0 {
			slice, sliceErr := chain.LoadSlice(cfg.Run.SliceFile)
			if sliceErr != nil {
				// Budget pacing degrades to static caps without the slice;
				// make that observable instead of silently weakening it.
				a.log.Warn("slice snapshot unreadable; budget pacing disabled", "error", sliceErr.Error())
			}
			decision := chain.Resolve(before, entries, slice, nowUTC())
			chain.AppendDecisionLog(cfg.Run.DecisionLog, chainName, decision)
			if decision.Blocked {
				a.log.Error("model chain blocked", "agent", chainName, "reason", decision.Reason)
				if !*noGitHub {
					a.gh.Annotate("error", "opencode-ci model chain", decision.Reason)
				}
				return 20
			}
			if decision.Degraded {
				degraded = true
				a.log.Warn("model chain degraded", "model", decision.Model, "reason", decision.Reason)
			}
			selectedModel = decision.Model
		}
	}
	if selectedModel != "" {
		a.log.Info("selected model", "model", selectedModel, "degraded", degraded)
	}

	// ── auth ────────────────────────────────────────────────────────────────
	apiKey := usageRes.key
	cliKeyEnv := splitCSV(uo.keyEnv)
	resolveEnv := cfg.KeyEnv
	if uo.keyEnv != "" {
		resolveEnv = cliKeyEnv
	}
	keyEnv := append(append([]string(nil), cfg.KeyEnv...), cliKeyEnv...)
	envNames := credentialEnvNames(keyEnv)
	var unsetEnv []string
	if !*noAuth {
		if apiKey == "" {
			k, source, kerr := usage.ResolveKey(uo.key, uo.keyFile, resolveEnv, "")
			if kerr != nil {
				a.log.Warn("no API key for auth.json; relying on existing opencode auth", "error", kerr.Error())
			} else {
				apiKey = k
				a.log.Debug("resolved API key for auth.json", "source", source)
			}
		}
		if apiKey != "" {
			a.registerSecret(apiKey)
			path, aerr := usage.EnsureAuth(*authDir, cfg.Run.AuthProvider, apiKey)
			if aerr != nil {
				fmt.Fprintf(a.stderr, "opencode-ci run: auth.json: %v\n", aerr)
				return 1
			}
			// The credential now lives in auth.json under the ephemeral data
			// dir; do not also expose it in the child process environment.
			unsetEnv = envNames
			a.log.Debug("wrote auth.json", "path", path, "provider", cfg.Run.AuthProvider)
		}
	}

	// Snapshot the daily ledger before the model starts. The model runs with
	// shell access in the checkout, so it could otherwise edit its own budget
	// history; restore the snapshot before appending this run's deltas.
	var ledgerSnapshot []byte
	ledgerHadFile := false
	ledgerWasMissing := false
	ledgerPath := cfg.Gate.Daily.Ledger
	ledgerWritable := !*noLedger && ledgerPath != ""
	if ledgerWritable {
		raw, rerr := safeio.ReadFile(ledgerPath, safeio.MaxLedgerBytes)
		switch {
		case rerr == nil:
			ledgerSnapshot = raw
			ledgerHadFile = true
		case errors.Is(rerr, os.ErrNotExist):
			ledgerWasMissing = true
		default:
			ledgerWritable = false
			a.log.Warn("could not snapshot ledger; it will not be modified", "error", rerr.Error())
		}
	}

	// ── execute ─────────────────────────────────────────────────────────────
	runRes, err := runner.Run(context.Background(), runner.Options{
		Binary:       cfg.OpenCode.Binary,
		Args:         fs.Args(),
		Prompt:       promptText,
		Model:        selectedModel,
		Agent:        cfg.Run.Agent,
		Format:       cfg.Run.Format,
		Archived:     cfg.Archived(),
		Auto:         cfg.AutoApprove(),
		Timeout:      runTimeout,
		ArtifactsDir: runDir,
		UnsetEnv:     unsetEnv,
		Stdout:       a.stdout,
		Stderr:       a.stderr,
		Log:          a.log,
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci run: %v\n", err)
		return 1
	}
	if werr := runner.WriteResult(filepath.Join(runDir, "run.json"), runRes); werr != nil {
		a.log.Warn("could not write run.json", "error", werr.Error())
	}
	if ledgerWritable {
		switch {
		case ledgerHadFile:
			if rerr := safeio.WriteFileAtomic(ledgerPath, ledgerSnapshot, 0o755, 0o644); rerr != nil {
				a.log.Warn("could not restore ledger snapshot", "error", rerr.Error())
				ledgerWritable = false
			}
		case ledgerWasMissing:
			if rerr := os.Remove(ledgerPath); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				a.log.Warn("could not remove ledger created during run", "error", rerr.Error())
				ledgerWritable = false
			}
		}
	}

	// ── post-run accounting ─────────────────────────────────────────────────
	var after *usage.Snapshot
	if !*noGate && !uo.offline {
		if *settle > 0 {
			a.log.Debug("waiting for usage to settle", "settle", settle.String())
			<-time.After(*settle)
		}
		postCtx, postCancel := context.WithTimeout(context.Background(), uo.timeout+5*time.Second)
		postRes, postErr := a.loadUsage(postCtx, cfg, uo)
		postCancel()
		if postErr != nil {
			a.log.Warn("post-run usage unavailable", "error", postErr.Error())
		} else {
			after = postRes.snap
			_ = writeJSONFile(filepath.Join(runDir, "usage-after.json"), after)
		}
	}
	if before != nil {
		_ = writeJSONFile(filepath.Join(runDir, "usage-before.json"), before)
	}
	deltas := gate.Deltas(before, after)
	if ledgerWritable && after != nil {
		var entries []gate.LedgerEntry
		for _, name := range usage.WindowNames {
			d := deltas[name]
			if d <= 0 {
				continue
			}
			entries = append(entries, gate.LedgerEntry{
				TS:     nowUTC(),
				Window: name,
				Delta:  d,
				RunID:  runID,
				Model:  selectedModel,
			})
		}
		if err := gate.AppendLedger(cfg.Gate.Daily.Ledger, entries...); err != nil {
			a.log.Warn("could not append ledger", "error", err.Error())
		}
	}

	secrets := logx.CleanSecrets(credentialCandidates(apiKey, envNames))
	summary := logx.RedactText(runSummary(selectedModel, &runSummaryInput{
		ExitCode:      runRes.ExitCode,
		Duration:      time.Duration(runRes.DurationMS) * time.Millisecond,
		TimedOut:      runRes.TimedOut,
		SessionID:     runRes.SessionID,
		Events:        runRes.Events,
		Cost:          runRes.Cost,
		Degraded:      degraded,
		MonthlyBefore: before,
		MonthlyAfter:  after,
	}), secrets)
	if werr := writeText(filepath.Join(runDir, "summary.md"), summary); werr != nil {
		a.log.Warn("could not write summary.md", "error", werr.Error())
	}

	// Scrub every artifact before the action uploads it. The credential is not
	// part of the prompt, but a tool or agent can echo environment values.
	redactArtifacts(runDir, secrets, a.log)

	if !*noGitHub && a.gh.Enabled {
		_ = a.gh.AppendSummary(summary)
		_ = a.gh.SetOutputs(redactMap(runOutputs(runRes, selectedModel, deltas, degraded, runDir), secrets))
	}

	// ── post-run delta guard ────────────────────────────────────────────────
	exitCode := runRes.ExitCode
	if runRes.TimedOut {
		exitCode = 124
	}
	if after != nil && cfg.Gate.RunDelta.MaxMonthlyPercent > 0 {
		if d := deltas["monthly"]; d > cfg.Gate.RunDelta.MaxMonthlyPercent {
			msg := fmt.Sprintf("this run consumed %.2fpp of the monthly window (limit %.2fpp)",
				d, cfg.Gate.RunDelta.MaxMonthlyPercent)
			if strings.EqualFold(cfg.Gate.RunDelta.Action, "block") {
				a.log.Error("post-run delta exceeded", "delta", d, "limit", cfg.Gate.RunDelta.MaxMonthlyPercent)
				if !*noGitHub {
					a.gh.Annotate("error", "opencode-ci run delta", msg)
				}
				exitCode = 21
			} else {
				a.log.Warn("post-run delta exceeded", "delta", d, "limit", cfg.Gate.RunDelta.MaxMonthlyPercent)
				if !*noGitHub {
					a.gh.Annotate("warning", "opencode-ci run delta", msg)
				}
			}
		}
	}

	a.log.Info("run finished", "run_id", runID, "exit_code", exitCode, "timed_out", runRes.TimedOut, "monthly_delta", deltas["monthly"])
	return exitCode
}

func (a *app) assemblePrompt(
	cfg config.Config,
	literal, file, templateName, templateDir string,
	vars stringList,
	contexts stringList,
	diffPath string,
	noPreamble bool,
	warn func(string),
) (string, prompt.Template, error) {
	sources := 0
	for _, s := range []string{literal, file, templateName} {
		if strings.TrimSpace(s) != "" {
			sources++
		}
	}
	if sources == 0 {
		return "", prompt.Template{}, errNoPrompt
	}
	if sources > 1 {
		return "", prompt.Template{}, fmt.Errorf("use only one of --prompt, --prompt-file, --prompt-template")
	}

	var tmpl prompt.Template
	var err error
	switch {
	case literal != "":
		tmpl = prompt.Template{Name: "inline", Description: "inline prompt", Body: literal}
	case file != "":
		tmpl, err = prompt.LoadFile(file)
	case templateName != "":
		tmpl, err = prompt.LoadNamed(templateDir, templateName)
	}
	if err != nil {
		return "", prompt.Template{}, err
	}

	parsedVars, err := parseVars(vars)
	if err != nil {
		return "", tmpl, err
	}
	renderOpts, err := promptRenderOptions(parsedVars, contexts, diffPath, cfg.Run.MaxContextBytes, noPreamble, warn)
	if err != nil {
		return "", tmpl, err
	}
	rendered, err := prompt.Render(tmpl, renderOpts)
	return rendered, tmpl, err
}

func runOutputs(res *runner.Result, model string, deltas map[string]float64, degraded bool, runDir string) map[string]string {
	outs := map[string]string{
		"exit_code":     strconv.Itoa(res.ExitCode),
		"timed_out":     strconv.FormatBool(res.TimedOut),
		"duration_ms":   strconv.FormatInt(res.DurationMS, 10),
		"session_id":    res.SessionID,
		"model":         model,
		"events":        strconv.Itoa(res.Events),
		"degraded":      strconv.FormatBool(degraded),
		"cost":          strconv.FormatFloat(res.Cost, 'f', 4, 64),
		"run_dir":       runDir,
		"response_file": res.ResponsePath,
	}
	for name, d := range deltas {
		outs[name+"_delta"] = strconv.FormatFloat(d, 'f', 2, 64)
	}
	return outs
}

// credentialEnvNames returns the configured key env names plus the defaults,
// ordered and de-duplicated, so both redaction and child-env scrubbing cover
// every variable the CLI could have read.
func credentialEnvNames(configured []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(configured)+len(usage.DefaultKeyEnvNames))
	add := func(names []string) {
		for _, name := range names {
			name = strings.TrimSpace(name)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	add(configured)
	add(usage.DefaultKeyEnvNames)
	return out
}

// credentialCandidates returns the resolved key plus any key exported by the
// environment, so --no-auth runs still scrub artifacts.
func credentialCandidates(apiKey string, envNames []string) []string {
	out := make([]string, 0, len(envNames)+1)
	if apiKey != "" {
		out = append(out, apiKey)
	}
	for _, name := range envNames {
		if v := os.Getenv(name); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func sanitizeID(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Now().UTC().Format("20060102T150405Z")
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := b.String()
	// A literal "." or ".." is still a path-traversal component after the
	// character filter above; give it a harmless single-component name.
	if out == "." || out == ".." {
		out = "run" + strings.Repeat("-", len(out))
	}
	return out
}
