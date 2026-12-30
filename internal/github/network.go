package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// RepoVariable is one Actions repository variable.
type RepoVariable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ListRepoVariables returns repository Actions variables as a name/value map.
// An App installation token without Actions variable read access gets HTTP
// 403 from this endpoint; callers should treat that as "unreadable", not
// "empty".
func (c *Client) ListRepoVariables(ctx context.Context, repo string) (map[string]string, error) {
	const perPage = 100
	out := map[string]string{}
	for page := 1; page <= 10; page++ {
		values := url.Values{}
		values.Set("per_page", strconv.Itoa(perPage))
		values.Set("page", strconv.Itoa(page))
		resp, err := c.send(ctx, http.MethodGet, repoPath(repo)+"/actions/variables?"+values.Encode(), nil, "")
		if err != nil {
			return nil, err
		}
		var body struct {
			TotalCount int            `json:"total_count"`
			Variables  []RepoVariable `json:"variables"`
		}
		if err := decode(resp, &body); err != nil {
			return nil, err
		}
		for _, v := range body.Variables {
			out[v.Name] = v.Value
		}
		if len(body.Variables) < perPage || len(out) >= body.TotalCount {
			break
		}
	}
	return out, nil
}

// CheckRun is one check run on a commit.
type CheckRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// ListCheckRuns lists check runs for a commit ref (SHA or branch).
func (c *Client) ListCheckRuns(ctx context.Context, repo, ref string) ([]CheckRun, error) {
	const perPage = 100
	var out []CheckRun
	for page := 1; page <= 10; page++ {
		values := url.Values{}
		values.Set("per_page", strconv.Itoa(perPage))
		values.Set("page", strconv.Itoa(page))
		path := fmt.Sprintf("%s/commits/%s/check-runs?", repoPath(repo), url.PathEscape(ref)) + values.Encode()
		resp, err := c.send(ctx, http.MethodGet, path, nil, "")
		if err != nil {
			return nil, err
		}
		var body struct {
			TotalCount int        `json:"total_count"`
			CheckRuns  []CheckRun `json:"check_runs"`
		}
		if err := decode(resp, &body); err != nil {
			return nil, err
		}
		out = append(out, body.CheckRuns...)
		if len(body.CheckRuns) < perPage || len(out) >= body.TotalCount {
			break
		}
	}
	return out, nil
}

// Environment is the subset of a deployment environment used for protection
// checks.
type Environment struct {
	Name                   string `json:"name"`
	DeploymentBranchPolicy *struct {
		ProtectedBranches bool `json:"protected_branches"`
	} `json:"deployment_branch_policy"`
	ProtectionRules []json.RawMessage `json:"protection_rules"`
}

// Protected reports whether the environment has any protection rule or a
// protected-branches deployment policy.
func (e *Environment) Protected() bool {
	if e == nil {
		return false
	}
	if e.DeploymentBranchPolicy != nil && e.DeploymentBranchPolicy.ProtectedBranches {
		return true
	}
	return len(e.ProtectionRules) > 0
}

// GetEnvironment reads one deployment environment. A missing environment
// returns (nil, nil); the caller decides whether that is a warning.
func (c *Client) GetEnvironment(ctx context.Context, repo, name string) (*Environment, error) {
	resp, err := c.send(ctx, http.MethodGet, fmt.Sprintf("%s/environments/%s", repoPath(repo), url.PathEscape(name)), nil, "")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, nil
	}
	var out Environment
	if err := decode(resp, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
