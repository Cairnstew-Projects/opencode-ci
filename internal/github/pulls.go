package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// PullRequest is the subset of a pull request used by repository helpers.
type PullRequest struct {
	Number         int       `json:"number"`
	HTMLURL        string    `json:"html_url"`
	State          string    `json:"state"`
	Title          string    `json:"title"`
	Draft          bool      `json:"draft"`
	CreatedAt      time.Time `json:"created_at"`
	MergeableState string    `json:"mergeable_state"`
	User           User      `json:"user"`
	Head           struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

// ListOpenPullRequests returns up to max open pull requests for a repository.
func (c *Client) ListOpenPullRequests(ctx context.Context, repo string, max int) ([]PullRequest, error) {
	if max <= 0 {
		max = 100
	}
	const perPage = 100
	var out []PullRequest
	for page := 1; page <= 10 && len(out) < max; page++ {
		values := url.Values{}
		values.Set("state", "open")
		values.Set("per_page", strconv.Itoa(perPage))
		values.Set("page", strconv.Itoa(page))
		resp, err := c.send(ctx, http.MethodGet, repoPath(repo)+"/pulls?"+values.Encode(), nil, "")
		if err != nil {
			return nil, err
		}
		var prs []PullRequest
		if err := decode(resp, &prs); err != nil {
			return nil, err
		}
		out = append(out, prs...)
		if len(prs) < perPage {
			break
		}
	}
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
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
