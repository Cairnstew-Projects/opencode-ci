package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/backoff"
)

// Client is a minimal GitHub REST client (stdlib only). It exists so the
// upstream issue pipeline never depends on a shelled-out `gh` for writes.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
	// Sleep is replaceable in tests. A nil Sleep waits with the request
	// context so cancellation stops a retry backoff promptly.
	Sleep func(time.Duration)
}

// Label is an issue label.
type Label struct {
	Name string `json:"name"`
}

// Issue is the subset of an issue the pipeline uses.
type Issue struct {
	Number        int     `json:"number"`
	Title         string  `json:"title"`
	Body          string  `json:"body"`
	State         string  `json:"state"`
	StateReason   string  `json:"state_reason"`
	HTMLURL       string  `json:"html_url"`
	Labels        []Label `json:"labels"`
	RepositoryURL string  `json:"repository_url"`
	// PullRequest is non-nil on entries from the issues endpoint that are
	// actually pull requests. repository_url is always /repos/o/r, so it
	// cannot be used to tell them apart.
	PullRequest json.RawMessage `json:"pull_request,omitempty"`
}

// Comment is an issue comment.
type Comment struct {
	ID      int64  `json:"id"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
	User    User   `json:"user"`
}

// User is the actor on a comment or issue. Type is "Bot" for GitHub Apps and
// app-like actors, which is how a trusted machine comment is told apart from a
// human copying the same marker.
type User struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// IsBot reports whether the user is a bot account.
func (u User) IsBot() bool {
	return u.Type == "Bot" || strings.HasSuffix(u.Login, "[bot]")
}

// HasLabel reports whether the issue carries the named label
// (case-insensitively).
func (i Issue) HasLabel(name string) bool {
	for _, l := range i.Labels {
		if strings.EqualFold(l.Name, name) {
			return true
		}
	}
	return false
}

// IssueRequest is the writable issue shape.
type IssueRequest struct {
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	Labels []string `json:"labels,omitempty"`
}

// RepoRef identifies a repository.
type RepoRef struct {
	Owner string
	Name  string
}

func (r RepoRef) String() string { return r.Owner + "/" + r.Name }

// APIError is a non-2xx response. It never carries the token.
type APIError struct {
	Status    int
	Method    string
	Path      string
	Message   string
	RateReset string
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("github: %s %s: HTTP %d", e.Method, e.Path, e.Status)
	if e.Message != "" {
		msg += ": " + e.Message
	}
	if e.RateReset != "" {
		msg += " (rate limit resets at " + e.RateReset + ")"
	}
	return msg
}

// IsStatus reports whether err is an APIError with the given status.
func IsStatus(err error, status int) bool {
	var api *APIError
	return errors.As(err, &api) && api.Status == status
}

// NewClient builds a client from the environment token.
func NewClient(token string) *Client {
	base := strings.TrimSpace(os.Getenv("OPENCODE_CI_GITHUB_API"))
	if base == "" {
		base = "https://api.github.com"
	}
	return NewClientURL(base, token)
}

// NewClientURL builds a client against an explicit base URL.
func NewClientURL(base, token string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(base, "/"),
		Token:   token,
		HTTP: &http.Client{
			Timeout: 20 * time.Second,
			// Transfers are detected from the 301 Location, so redirects must
			// not be followed silently.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (c *Client) send(ctx context.Context, method, path string, payload any, etag string) (*http.Response, error) {
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("github: encode request: %w", err)
		}
	}
	for attempt := 0; attempt < 3; attempt++ {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
		if err != nil {
			return nil, fmt.Errorf("github: build request: %w", err)
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		req.Header.Set("User-Agent", "opencode-ci")
		if c.Token != "" {
			req.Header.Set("Authorization", "Bearer "+c.Token)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}

		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, fmt.Errorf("github: %s %s: %w", method, path, err)
		}
		if !retryableResponse(method, resp) {
			return resp, nil
		}
		// Rate limit or transient server error: drain, back off, retry.
		wait := retryAfter(resp)
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if attempt == 2 {
			return nil, &APIError{Status: resp.StatusCode, Method: method, Path: path, Message: "retries exhausted", RateReset: resp.Header.Get("x-ratelimit-reset")}
		}
		if serr := c.sleep(ctx, wait); serr != nil {
			return nil, fmt.Errorf("github: %s %s: %w", method, path, serr)
		}
	}
	return nil, errors.New("github: unreachable")
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.Sleep(d)
		return ctx.Err()
	}
	return backoff.Sleep(ctx, d)
}

// retryableResponse reports whether a response is a transient failure or a
// GitHub (primary or secondary) rate limit. GitHub rate limits commonly arrive
// as 403 with x-ratelimit-remaining: 0 or a rate-limit body, not 429.
//
// Rate-limit responses are rejected before processing, so retrying them is safe
// for any method. A 5xx response may already have been processed, so only
// idempotent methods are retried; retrying a POST could create a duplicate
// issue, comment, or workflow dispatch.
func retryableResponse(method string, resp *http.Response) bool {
	if resp.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if resp.StatusCode >= 500 {
		return idempotentMethod(method)
	}
	if resp.StatusCode != http.StatusForbidden {
		return false
	}
	if resp.Header.Get("Retry-After") != "" || resp.Header.Get("x-ratelimit-remaining") == "0" {
		return true
	}
	peek, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(peek), resp.Body), resp.Body}
	low := strings.ToLower(string(peek))
	return strings.Contains(low, "rate limit")
}

func idempotentMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodDelete:
		return true
	default:
		return false
	}
}

func retryAfter(resp *http.Response) time.Duration {
	if v := strings.TrimSpace(resp.Header.Get("Retry-After")); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs >= 0 && secs <= 60 {
			return time.Duration(secs) * time.Second
		}
	}
	if v := strings.TrimSpace(resp.Header.Get("x-ratelimit-reset")); v != "" {
		if epoch, err := strconv.ParseInt(v, 10, 64); err == nil {
			if d := time.Until(time.Unix(epoch, 0)); d > 0 {
				if d > time.Minute {
					d = time.Minute
				}
				return d
			}
		}
	}
	return time.Second
}

func decode(resp *http.Response, out any) error {
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("github: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return &APIError{
			Status:    resp.StatusCode,
			Method:    resp.Request.Method,
			Path:      resp.Request.URL.Path,
			Message:   msg,
			RateReset: resp.Header.Get("x-ratelimit-reset"),
		}
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("github: decode response: %w", err)
		}
	}
	return nil
}

func repoPath(repo string) string {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return "/repos/" + url.PathEscape(repo)
	}
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

// Transfer describes a transferred issue (HTTP 301).
type Transfer struct {
	Repo   RepoRef
	Number int
}

// GetIssue returns one issue. A 304 yields (nil, etag, nil, nil). A 301 from a
// transferred issue yields the destination in Transfer.
func (c *Client) GetIssue(ctx context.Context, repo string, number int, etag string) (*Issue, string, *Transfer, error) {
	path := fmt.Sprintf("%s/issues/%d", repoPath(repo), number)
	resp, err := c.send(ctx, http.MethodGet, path, nil, etag)
	if err != nil {
		return nil, "", nil, err
	}
	switch resp.StatusCode {
	case http.StatusNotModified:
		resp.Body.Close()
		return nil, etag, nil, nil
	case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		loc := resp.Header.Get("Location")
		resp.Body.Close()
		ref, num, ok := parseIssueLocation(loc)
		if !ok {
			return nil, "", nil, &APIError{Status: resp.StatusCode, Method: http.MethodGet, Path: path, Message: "issue transferred to an unparseable location"}
		}
		return nil, "", &Transfer{Repo: ref, Number: num}, nil
	}
	var issue Issue
	if err := decode(resp, &issue); err != nil {
		return nil, "", nil, err
	}
	return &issue, resp.Header.Get("ETag"), nil, nil
}

func parseIssueLocation(loc string) (RepoRef, int, bool) {
	u, err := url.Parse(loc)
	if err != nil {
		return RepoRef{}, 0, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	// repos/{owner}/{repo}/issues/{number}
	if len(parts) != 5 || parts[0] != "repos" || parts[3] != "issues" {
		return RepoRef{}, 0, false
	}
	n, err := strconv.Atoi(parts[4])
	if err != nil {
		return RepoRef{}, 0, false
	}
	return RepoRef{Owner: parts[1], Name: parts[2]}, n, true
}

// CreateIssue opens an issue.
func (c *Client) CreateIssue(ctx context.Context, repo string, req IssueRequest) (*Issue, error) {
	resp, err := c.send(ctx, http.MethodPost, repoPath(repo)+"/issues", req, "")
	if err != nil {
		return nil, err
	}
	var issue Issue
	if err := decode(resp, &issue); err != nil {
		return nil, err
	}
	return &issue, nil
}

// UpdateIssue edits an issue.
func (c *Client) UpdateIssue(ctx context.Context, repo string, number int, req IssueRequest) (*Issue, error) {
	resp, err := c.send(ctx, http.MethodPatch, fmt.Sprintf("%s/issues/%d", repoPath(repo), number), req, "")
	if err != nil {
		return nil, err
	}
	var issue Issue
	if err := decode(resp, &issue); err != nil {
		return nil, err
	}
	return &issue, nil
}

// ListOpenIssues returns open issues, optionally filtered by label, capped at
// max. It is used for marker-based dedupe because HTML comments are not
// reliably searchable.
func (c *Client) ListOpenIssues(ctx context.Context, repo, label string, max int) ([]Issue, error) {
	if max <= 0 {
		max = 100
	}
	var out []Issue
	for page := 1; len(out) < max && page <= 5; page++ {
		values := url.Values{}
		values.Set("state", "open")
		values.Set("per_page", "100")
		values.Set("sort", "created")
		values.Set("direction", "desc")
		values.Set("page", strconv.Itoa(page))
		if label != "" {
			values.Set("labels", label)
		}
		resp, err := c.send(ctx, http.MethodGet, repoPath(repo)+"/issues?"+values.Encode(), nil, "")
		if err != nil {
			return nil, err
		}
		var pageIssues []Issue
		if err := decode(resp, &pageIssues); err != nil {
			return nil, err
		}
		for _, issue := range pageIssues {
			// The issues endpoint also returns pull requests.
			if issue.Number == 0 || issue.PullRequest != nil {
				continue
			}
			out = append(out, issue)
			if len(out) >= max {
				break
			}
		}
		if len(pageIssues) < 100 {
			break
		}
	}
	return out, nil
}

// ListComments returns issue comments up to max.
func (c *Client) ListComments(ctx context.Context, repo string, number, max int) ([]Comment, error) {
	if max <= 0 {
		max = 100
	}
	var out []Comment
	for page := 1; len(out) < max && page <= 10; page++ {
		path := fmt.Sprintf("%s/issues/%d/comments?per_page=100&page=%d", repoPath(repo), number, page)
		resp, err := c.send(ctx, http.MethodGet, path, nil, "")
		if err != nil {
			return nil, err
		}
		var batch []Comment
		if err := decode(resp, &batch); err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if len(batch) < 100 {
			break
		}
	}
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
}

// CreateComment posts a comment.
func (c *Client) CreateComment(ctx context.Context, repo string, number int, body string) (*Comment, error) {
	resp, err := c.send(ctx, http.MethodPost, fmt.Sprintf("%s/issues/%d/comments", repoPath(repo), number), map[string]string{"body": body}, "")
	if err != nil {
		return nil, err
	}
	var comment Comment
	if err := decode(resp, &comment); err != nil {
		return nil, err
	}
	return &comment, nil
}

// UpdateComment edits a comment by id.
func (c *Client) UpdateComment(ctx context.Context, repo string, id int64, body string) (*Comment, error) {
	resp, err := c.send(ctx, http.MethodPatch, fmt.Sprintf("%s/issues/comments/%d", repoPath(repo), id), map[string]string{"body": body}, "")
	if err != nil {
		return nil, err
	}
	var comment Comment
	if err := decode(resp, &comment); err != nil {
		return nil, err
	}
	return &comment, nil
}

// AddLabels adds labels, ignoring already-present ones.
func (c *Client) AddLabels(ctx context.Context, repo string, number int, labels []string) error {
	if len(labels) == 0 {
		return nil
	}
	resp, err := c.send(ctx, http.MethodPost, fmt.Sprintf("%s/issues/%d/labels", repoPath(repo), number), map[string][]string{"labels": labels}, "")
	if err != nil {
		return err
	}
	return decode(resp, nil)
}

// RemoveLabel removes one label; a missing label is not an error.
func (c *Client) RemoveLabel(ctx context.Context, repo string, number int, label string) error {
	path := fmt.Sprintf("%s/issues/%d/labels/%s", repoPath(repo), number, url.PathEscape(label))
	resp, err := c.send(ctx, http.MethodDelete, path, nil, "")
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil
	}
	return decode(resp, nil)
}

// CreateLabel creates a label; an existing label is not an error.
func (c *Client) CreateLabel(ctx context.Context, repo, name, color, description string) error {
	payload := map[string]string{"name": name, "color": color, "description": description}
	resp, err := c.send(ctx, http.MethodPost, repoPath(repo)+"/labels", payload, "")
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnprocessableEntity {
		resp.Body.Close()
		return nil // already exists
	}
	return decode(resp, nil)
}

// RepoInfo is the subset used by diagnostics.
type RepoInfo struct {
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
	Archived      bool   `json:"archived"`
	HasIssues     bool   `json:"has_issues"`
	Private       bool   `json:"private"`
}

// GetRepo fetches repository metadata.
func (c *Client) GetRepo(ctx context.Context, repo string) (*RepoInfo, error) {
	resp, err := c.send(ctx, http.MethodGet, repoPath(repo), nil, "")
	if err != nil {
		return nil, err
	}
	var info RepoInfo
	if err := decode(resp, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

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

// ListLabels returns repository labels up to 100.
func (c *Client) ListLabels(ctx context.Context, repo string) ([]Label, error) {
	resp, err := c.send(ctx, http.MethodGet, repoPath(repo)+"/labels?per_page=100", nil, "")
	if err != nil {
		return nil, err
	}
	var out []Label
	if err := decode(resp, &out); err != nil {
		return nil, err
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
		if err := decode(resp, &body); err != nil {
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

// CloseIssue closes an issue with an optional state reason (completed,
// not_planned, or empty). The failure sweep uses it to retire an issue after
// the workflow passes again.
func (c *Client) CloseIssue(ctx context.Context, repo string, number int, reason string) (*Issue, error) {
	payload := map[string]string{"state": "closed"}
	if reason != "" {
		payload["state_reason"] = reason
	}
	resp, err := c.send(ctx, http.MethodPatch, fmt.Sprintf("%s/issues/%d", repoPath(repo), number), payload, "")
	if err != nil {
		return nil, err
	}
	var issue Issue
	if err := decode(resp, &issue); err != nil {
		return nil, err
	}
	return &issue, nil
}

// PullRequest is the subset of a pull request used by repository helpers.
type PullRequest struct {
	Number  int    `json:"number"`
	HTMLURL string `json:"html_url"`
	State   string `json:"state"`
	Title   string `json:"title"`
	Head    struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

// PullRequestRequest opens a pull request.
type PullRequestRequest struct {
	Title string `json:"title"`
	Head  string `json:"head"`
	Base  string `json:"base"`
	Body  string `json:"body,omitempty"`
	Draft bool   `json:"draft,omitempty"`
}

// CreatePullRequest opens a pull request. Head is owner:branch, matching the
// REST parameter, so the caller does not have to assemble it.
func (c *Client) CreatePullRequest(ctx context.Context, repo string, req PullRequestRequest) (*PullRequest, error) {
	resp, err := c.send(ctx, http.MethodPost, repoPath(repo)+"/pulls", req, "")
	if err != nil {
		return nil, err
	}
	var pr PullRequest
	if err := decode(resp, &pr); err != nil {
		return nil, err
	}
	return &pr, nil
}

// FindOpenPullRequest returns the open pull request whose head is
// owner:branch, or nil. It makes a re-run idempotent: an existing PR is updated
// by the push rather than duplicated.
func (c *Client) FindOpenPullRequest(ctx context.Context, repo, owner, branch, base string) (*PullRequest, error) {
	values := url.Values{}
	values.Set("state", "open")
	values.Set("head", owner+":"+branch)
	if base != "" {
		values.Set("base", base)
	}
	resp, err := c.send(ctx, http.MethodGet, repoPath(repo)+"/pulls?"+values.Encode(), nil, "")
	if err != nil {
		return nil, err
	}
	var prs []PullRequest
	if err := decode(resp, &prs); err != nil {
		return nil, err
	}
	if len(prs) == 0 {
		return nil, nil
	}
	return &prs[0], nil
}

// UpdatePullRequestBody replaces a pull request's body (re-runs refresh the
// run summary in place).
func (c *Client) UpdatePullRequestBody(ctx context.Context, repo string, number int, body string) (*PullRequest, error) {
	resp, err := c.send(ctx, http.MethodPatch, fmt.Sprintf("%s/pulls/%d", repoPath(repo), number), map[string]string{"body": body}, "")
	if err != nil {
		return nil, err
	}
	var pr PullRequest
	if err := decode(resp, &pr); err != nil {
		return nil, err
	}
	return &pr, nil
}
