package network

import (
	"context"
	"errors"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// fakeAPI is a hermetic API for collector tests: every method serves a
// per-repository fixture.
type fakeAPI struct {
	workflow    map[string]*github.WorkflowInfo
	workflowErr map[string]error
	files       map[string][]byte // key: repo + "|" + path
	fileErr     map[string]error
	vars        map[string]map[string]string
	varsErr     map[string]error
	ciIssues    map[string][]github.Issue
	ciErr       map[string]error
	needsHuman  map[string][]github.Issue
	needsErr    map[string]error
	prs         map[string][]github.PullRequest
	prsErr      map[string]error
	checkRuns   map[string][]github.CheckRun // key: repo + "|" + sha
	checkErr    map[string]error
	runs        map[string][]github.WorkflowRun
	runsTrunc   map[string]bool
	runsErr     map[string]error
	env         map[string]*github.Environment
	envErr      map[string]error
	requests    []string
}

func (f *fakeAPI) note(call, repo string) { f.requests = append(f.requests, call+" "+repo) }

func (f *fakeAPI) GetWorkflow(_ context.Context, repo, _ string) (*github.WorkflowInfo, error) {
	f.note("GetWorkflow", repo)
	if err := f.workflowErr[repo]; err != nil {
		return nil, err
	}
	if wf := f.workflow[repo]; wf != nil {
		return wf, nil
	}
	return &github.WorkflowInfo{ID: 1, Name: "opencode ci", Path: ".github/workflows/opencode-ci.yml", State: "active"}, nil
}

func (f *fakeAPI) GetFile(_ context.Context, repo, path, _ string) ([]byte, string, bool, error) {
	f.note("GetFile", repo)
	key := repo + "|" + path
	if err := f.fileErr[key]; err != nil {
		return nil, "", false, err
	}
	data, ok := f.files[key]
	if !ok {
		return nil, "", false, nil
	}
	return data, "sha", true, nil
}

func (f *fakeAPI) ListRepoVariables(_ context.Context, repo string) (map[string]string, error) {
	f.note("ListRepoVariables", repo)
	if err := f.varsErr[repo]; err != nil {
		return nil, err
	}
	return f.vars[repo], nil
}

func (f *fakeAPI) ListOpenIssues(_ context.Context, repo, label string, _ int) ([]github.Issue, error) {
	f.note("ListOpenIssues "+label, repo)
	switch label {
	case "ci-failure":
		if err := f.ciErr[repo]; err != nil {
			return nil, err
		}
		return f.ciIssues[repo], nil
	default:
		if err := f.needsErr[repo]; err != nil {
			return nil, err
		}
		return f.needsHuman[repo], nil
	}
}

func (f *fakeAPI) ListOpenPullRequests(_ context.Context, repo string, _ int) ([]github.PullRequest, error) {
	f.note("ListOpenPullRequests", repo)
	if err := f.prsErr[repo]; err != nil {
		return nil, err
	}
	return f.prs[repo], nil
}

func (f *fakeAPI) ListCheckRuns(_ context.Context, repo, ref string) ([]github.CheckRun, error) {
	f.note("ListCheckRuns", repo)
	key := repo + "|" + ref
	if err := f.checkErr[key]; err != nil {
		return nil, err
	}
	return f.checkRuns[key], nil
}

func (f *fakeAPI) ListWorkflowRuns(_ context.Context, repo string, _ time.Time, _ string, _ int) ([]github.WorkflowRun, bool, error) {
	f.note("ListWorkflowRuns", repo)
	if err := f.runsErr[repo]; err != nil {
		return nil, false, err
	}
	return f.runs[repo], f.runsTrunc[repo], nil
}

func (f *fakeAPI) GetEnvironment(_ context.Context, repo, _ string) (*github.Environment, error) {
	f.note("GetEnvironment", repo)
	if err := f.envErr[repo]; err != nil {
		return nil, err
	}
	return f.env[repo], nil
}

var errFake = errors.New("fake failure")
