package network

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/runner"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

// ArtifactAPI is the read-only artifact surface per-repository usage needs.
type ArtifactAPI interface {
	ListArtifacts(ctx context.Context, repo string, since time.Time, max int) ([]github.Artifact, error)
	DownloadArtifact(ctx context.Context, repo string, artifactID int64, maxBytes int64) ([]byte, error)
}

var _ ArtifactAPI = (*github.Client)(nil)

// UsageCollectOptions bounds one artifact usage collection pass.
type UsageCollectOptions struct {
	Now              time.Time
	Since            time.Time
	MaxArtifacts     int
	MaxArtifactBytes int64
}

func (o *UsageCollectOptions) defaults() {
	if o.MaxArtifacts <= 0 {
		o.MaxArtifacts = 300
	}
	if o.MaxArtifactBytes <= 0 {
		o.MaxArtifactBytes = 5 << 20
	}
}

// CollectUsage scans the Actions artifacts of each repository and extracts one
// UsageObservation per run.json it finds, with timestamps from run.json and
// window deltas from the sibling usage-before/usage-after snapshots. Repos and
// artifacts are processed in deterministic order; non-opencode, expired, and
// oversized artifacts are counted as skipped, and API failures are recorded in
// errors rather than aborting the pass.
func CollectUsage(ctx context.Context, api ArtifactAPI, repos []string, opts UsageCollectOptions) ([]UsageObservation, []UsageError, int) {
	opts.defaults()
	var (
		observations []UsageObservation
		errs         []UsageError
		skipped      int
	)
	for _, repo := range repos {
		if ctx.Err() != nil {
			break
		}
		artifacts, err := api.ListArtifacts(ctx, repo, opts.Since, opts.MaxArtifacts)
		if err != nil {
			errs = append(errs, UsageError{Repo: repo, Error: err.Error()})
			continue
		}
		for _, art := range artifacts {
			if ctx.Err() != nil {
				break
			}
			if art.Expired || art.SizeInBytes > opts.MaxArtifactBytes || !isOpencodeArtifact(art.Name) {
				skipped++
				continue
			}
			if !art.CreatedAt.IsZero() && (art.CreatedAt.Before(opts.Since) || art.CreatedAt.After(opts.Now)) {
				skipped++
				continue
			}
			data, derr := api.DownloadArtifact(ctx, repo, art.ID, opts.MaxArtifactBytes)
			if derr != nil {
				errs = append(errs, UsageError{Repo: repo, Artifact: art.ID, Name: art.Name, Error: derr.Error()})
				continue
			}
			obs, serr := parseArtifactZip(repo, art, data)
			if serr != nil {
				errs = append(errs, UsageError{Repo: repo, Artifact: art.ID, Name: art.Name, Error: serr.Error()})
				continue
			}
			if len(obs) == 0 {
				skipped++
				continue
			}
			for _, o := range obs {
				if o.startedAt.Before(opts.Since) || o.startedAt.After(opts.Now) {
					skipped++
					continue
				}
				observations = append(observations, o)
			}
		}
	}
	return observations, errs, skipped
}

func isOpencodeArtifact(name string) bool {
	return strings.HasPrefix(name, "opencode-ci-") ||
		strings.HasPrefix(name, "opencode-pr-review-") ||
		strings.HasPrefix(name, "opencode-issue-")
}

// artifactTask derives the logical task name and workflow run id from an
// artifact name: opencode-ci-<runid>-<job>, opencode-pr-review-<runid>, or
// opencode-issue-<runid>.
func artifactTask(a github.Artifact) (string, int64) {
	runID := a.WorkflowRun.ID
	name := a.Name
	switch {
	case strings.HasPrefix(name, "opencode-pr-review-"):
		if n, err := strconv.ParseInt(strings.TrimPrefix(name, "opencode-pr-review-"), 10, 64); err == nil {
			runID = n
		}
		return "pr-review", runID
	case strings.HasPrefix(name, "opencode-issue-"):
		if n, err := strconv.ParseInt(strings.TrimPrefix(name, "opencode-issue-"), 10, 64); err == nil {
			runID = n
		}
		return "issue", runID
	case strings.HasPrefix(name, "opencode-ci-"):
		rest := strings.TrimPrefix(name, "opencode-ci-")
		if base, task, ok := strings.Cut(rest, "-"); ok {
			if n, err := strconv.ParseInt(base, 10, 64); err == nil {
				runID = n
			}
			return task, runID
		}
		if n, err := strconv.ParseInt(rest, 10, 64); err == nil {
			runID = n
		}
		return "run", runID
	}
	return name, runID
}

type artifactRunJSON struct {
	ExitCode   int                `json:"exitCode"`
	DurationMS int64              `json:"durationMs"`
	SessionID  string             `json:"sessionId"`
	Model      string             `json:"model"`
	Cost       float64            `json:"cost"`
	Tokens     map[string]float64 `json:"tokens"`
	StartedAt  time.Time          `json:"startedAt"`
	FinishedAt time.Time          `json:"finishedAt"`
}

func parseArtifactZip(repo string, art github.Artifact, data []byte) ([]UsageObservation, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("invalid artifact zip: %w", err)
	}
	type runEntry struct {
		dir string
		run artifactRunJSON
	}
	var (
		runs    []runEntry
		before  = map[string]*usage.Snapshot{}
		after   = map[string]*usage.Snapshot{}
		events  = map[string]*zip.File{}
		walkErr error
	)
	for _, f := range zr.File {
		name := path.Clean(strings.TrimPrefix(f.Name, "/"))
		if f.FileInfo().IsDir() {
			continue
		}
		dir := path.Dir(name)
		switch path.Base(name) {
		case "run.json":
			raw, rerr := readZipEntry(f, 1<<20)
			if rerr != nil {
				walkErr = rerr
				continue
			}
			var rj artifactRunJSON
			if jerr := json.Unmarshal(raw, &rj); jerr != nil {
				continue
			}
			runs = append(runs, runEntry{dir: dir, run: rj})
		case "events.ndjson":
			events[dir] = f
		case "usage-before.json":
			if raw, rerr := readZipEntry(f, 1<<20); rerr == nil {
				if snap, perr := usage.Parse(raw); perr == nil {
					before[dir] = snap
				}
			}
		case "usage-after.json":
			if raw, rerr := readZipEntry(f, 1<<20); rerr == nil {
				if snap, perr := usage.Parse(raw); perr == nil {
					after[dir] = snap
				}
			}
		}
	}
	if walkErr != nil {
		return nil, walkErr
	}
	if len(runs) == 0 {
		return nil, nil
	}
	task, runID := artifactTask(art)
	out := make([]UsageObservation, 0, len(runs))
	for _, e := range runs {
		start := e.run.StartedAt
		if start.IsZero() {
			start = art.CreatedAt
		}
		if start.IsZero() {
			continue
		}
		start = start.UTC()
		obs := UsageObservation{
			Repo:       repo,
			Task:       task,
			RunID:      runID,
			ArtifactID: art.ID,
			Artifact:   art.Name,
			SessionID:  e.run.SessionID,
			Model:      e.run.Model,
			StartedAt:  start.Format(time.RFC3339),
			DurationMS: e.run.DurationMS,
			ExitCode:   e.run.ExitCode,
			Cost:       e.run.Cost,
			startedAt:  start,
		}
		if !e.run.FinishedAt.IsZero() {
			obs.finishedAt = e.run.FinishedAt.UTC()
			obs.FinishedAt = obs.finishedAt.Format(time.RFC3339)
		}
		if len(e.run.Tokens) > 0 {
			obs.Tokens = cloneTokens(e.run.Tokens)
		}
		// Artifacts written before ParseEvents learned the `part` event shape
		// have no cost/tokens in run.json; recover them from the preserved
		// events.ndjson in the same directory.
		if len(obs.Tokens) == 0 || obs.Cost == 0 {
			if ef := events[e.dir]; ef != nil {
				if summary, ok := parseZipEvents(ef); ok {
					if len(obs.Tokens) == 0 && len(summary.Tokens) > 0 {
						obs.Tokens = cloneTokens(summary.Tokens)
					}
					if obs.Cost == 0 {
						obs.Cost = summary.Cost
					}
				}
			}
		}
		if b, a := before[e.dir], after[e.dir]; b != nil && a != nil {
			deltas := make(map[string]float64, len(usage.WindowNames))
			for _, w := range usage.WindowNames {
				d := a.Usage.Get(w).Percent - b.Usage.Get(w).Percent
				if d < 0 {
					d = 0
				}
				deltas[w] = round4(d)
			}
			obs.Windows = deltas
		}
		out = append(out, obs)
	}
	return out, nil
}

func parseZipEvents(f *zip.File) (runner.EventSummary, bool) {
	rc, err := f.Open()
	if err != nil {
		return runner.EventSummary{}, false
	}
	defer rc.Close()
	summary, err := runner.ParseEventsReader(io.LimitReader(rc, 8<<20))
	if err != nil {
		return runner.EventSummary{}, false
	}
	return summary, true
}

func readZipEntry(f *zip.File, max int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("artifact entry %s: %w", f.Name, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, max+1))
	if err != nil {
		return nil, fmt.Errorf("artifact entry %s: %w", f.Name, err)
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("artifact entry %s exceeds %d bytes", f.Name, max)
	}
	return data, nil
}

func cloneTokens(in map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
