package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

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

// ListIssues returns issues in the requested state ("open", "closed", or
// "all"), optionally filtered by label, capped at max. It is used for
// marker-based dedupe because HTML comments are not reliably searchable.
func (c *Client) ListIssues(ctx context.Context, repo, label, state string, max int) ([]Issue, error) {
	if max <= 0 {
		max = 100
	}
	if state == "" {
		state = "open"
	}
	var out []Issue
	for page := 1; len(out) < max && page <= 5; page++ {
		values := url.Values{}
		values.Set("state", state)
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

// ListOpenIssues returns open issues, optionally filtered by label, capped at
// max.
func (c *Client) ListOpenIssues(ctx context.Context, repo, label string, max int) ([]Issue, error) {
	return c.ListIssues(ctx, repo, label, "open", max)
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

// ReopenIssue reopens a closed issue with state reason "reopened".
func (c *Client) ReopenIssue(ctx context.Context, repo string, number int) (*Issue, error) {
	payload := map[string]string{"state": "open", "state_reason": "reopened"}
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
