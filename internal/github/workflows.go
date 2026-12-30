package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// DispatchWorkflow triggers a workflow_dispatch run.
func (c *Client) DispatchWorkflow(ctx context.Context, repo, workflow, ref string, inputs map[string]string) error {
	if ref == "" {
		ref = "main"
	}
	payload := map[string]any{"ref": ref}
	if len(inputs) > 0 {
		payload["inputs"] = inputs
	}
	path := fmt.Sprintf("%s/actions/workflows/%s/dispatches", repoPath(repo), url.PathEscape(workflow))
	resp, err := c.send(ctx, http.MethodPost, path, payload, "")
	if err != nil {
		return err
	}
	return decode(resp, nil)
}

// SearchIssues runs an issue search and returns up to max results. It is how
// the sweep finds proposals across repositories in one query.
func (c *Client) SearchIssues(ctx context.Context, query string, max int) ([]Issue, error) {
	if max <= 0 {
		max = 50
	}
	var out []Issue
	for page := 1; len(out) < max && page <= 5; page++ {
		values := url.Values{}
		values.Set("q", query)
		values.Set("per_page", "100")
		values.Set("page", strconv.Itoa(page))
		resp, err := c.send(ctx, http.MethodGet, "/search/issues?"+values.Encode(), nil, "")
		if err != nil {
			return nil, err
		}
		var body struct {
			TotalCount int     `json:"total_count"`
			Items      []Issue `json:"items"`
		}
		if err := decode(resp, &body); err != nil {
			return nil, err
		}
		out = append(out, body.Items...)
		if len(body.Items) < 100 {
			break
		}
	}
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
}

// InstallationRepo lists one repository visible to an installation token.
type InstallationRepo struct {
	FullName string `json:"full_name"`
}

// InstallationRepos returns every repository covered by an installation token.
//
// The endpoint paginates at 100 per page and an account can own more than that,
// so a single page silently under-reports coverage — which looks exactly like
// "the App is not installed here".
func (c *Client) InstallationRepos(ctx context.Context) ([]InstallationRepo, error) {
	const perPage = 100
	var out []InstallationRepo
	for page := 1; page <= 20; page++ {
		path := fmt.Sprintf("/installation/repositories?per_page=%d&page=%d", perPage, page)
		resp, err := c.send(ctx, http.MethodGet, path, nil, "")
		if err != nil {
			return nil, err
		}
		var body struct {
			TotalCount   int                `json:"total_count"`
			Repositories []InstallationRepo `json:"repositories"`
		}
		if err := decode(resp, &body); err != nil {
			return nil, err
		}
		out = append(out, body.Repositories...)
		if len(body.Repositories) < perPage || len(out) >= body.TotalCount {
			break
		}
	}
	return out, nil
}

// WorkflowInfo is the subset used by diagnostics.
type WorkflowInfo struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	State string `json:"state"`
}

// GetWorkflow resolves a workflow file name in a repository.
func (c *Client) GetWorkflow(ctx context.Context, repo, file string) (*WorkflowInfo, error) {
	resp, err := c.send(ctx, http.MethodGet, fmt.Sprintf("%s/actions/workflows/%s", repoPath(repo), url.PathEscape(file)), nil, "")
	if err != nil {
		return nil, err
	}
	var out WorkflowInfo
	if err := decode(resp, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowRun is the subset of an Actions run the failure sweep needs.
type WorkflowRun struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	Event      string    `json:"event"`
	HeadBranch string    `json:"head_branch"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	HTMLURL    string    `json:"html_url"`
	RunNumber  int       `json:"run_number"`
	RunAttempt int       `json:"run_attempt"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// ListWorkflowRuns returns runs created at or after since, newest first, up to
// max. An empty status means every run; otherwise status filters by state or
// conclusion ("failure", "in_progress", ...). The second result is true when
// the listing is not provably complete (page budget exhausted, or a page ended
// short of total_count), which callers must use to avoid treating a truncated
// listing as "everything is green".
func (c *Client) ListWorkflowRuns(ctx context.Context, repo string, since time.Time, status string, max int) ([]WorkflowRun, bool, error) {
	if max <= 0 {
		max = 300
	}
	const perPage = 100
	const maxPages = 20
	var out []WorkflowRun
	total := 0
	complete := false
	for page := 1; page <= maxPages && len(out) < max; page++ {
		values := url.Values{}
		values.Set("created", ">="+since.UTC().Format(time.RFC3339))
		values.Set("per_page", strconv.Itoa(perPage))
		values.Set("page", strconv.Itoa(page))
		if status != "" {
			values.Set("status", status)
		}
		resp, err := c.send(ctx, http.MethodGet, repoPath(repo)+"/actions/runs?"+values.Encode(), nil, "")
		if err != nil {
			return nil, false, err
		}
		var body struct {
			TotalCount   int           `json:"total_count"`
			WorkflowRuns []WorkflowRun `json:"workflow_runs"`
		}
		if err := decodeLimit(resp, &body, 8<<20); err != nil {
			return nil, false, err
		}
		total = body.TotalCount
		out = append(out, body.WorkflowRuns...)
		if len(body.WorkflowRuns) < perPage || len(out) >= body.TotalCount {
			complete = true
			break
		}
	}
	// total > len(out) covers a short page in the middle of the listing: the
	// API still claims more runs than were returned, so recovery cannot be
	// inferred from what we saw.
	truncated := !complete || total > len(out)
	if len(out) > max {
		return out[:max], true, nil
	}
	return out, truncated, nil
}

// WorkflowStep is one step of an Actions job.
type WorkflowStep struct {
	Name       string `json:"name"`
	Number     int    `json:"number"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// WorkflowJob is the subset of a job the failure digest shows.
type WorkflowJob struct {
	ID         int64          `json:"id"`
	Name       string         `json:"name"`
	Status     string         `json:"status"`
	Conclusion string         `json:"conclusion"`
	HTMLURL    string         `json:"html_url"`
	Steps      []WorkflowStep `json:"steps"`
}

// ListRunJobs returns the jobs of one run. A workflow that fans out across a
// matrix can exceed 100 jobs, so it follows pages like the other list calls.
func (c *Client) ListRunJobs(ctx context.Context, repo string, runID int64) ([]WorkflowJob, error) {
	const perPage = 100
	var out []WorkflowJob
	for page := 1; page <= 10; page++ {
		path := fmt.Sprintf("%s/actions/runs/%d/jobs?filter=latest&per_page=%d&page=%d",
			repoPath(repo), runID, perPage, page)
		resp, err := c.send(ctx, http.MethodGet, path, nil, "")
		if err != nil {
			return nil, err
		}
		var body struct {
			TotalCount int           `json:"total_count"`
			Jobs       []WorkflowJob `json:"jobs"`
		}
		if err := decode(resp, &body); err != nil {
			return nil, err
		}
		out = append(out, body.Jobs...)
		if len(body.Jobs) < perPage || len(out) >= body.TotalCount {
			break
		}
	}
	return out, nil
}
