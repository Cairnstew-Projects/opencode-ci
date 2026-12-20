package github

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Escape each path segment while keeping slashes: repository file paths contain
// slashes that are part of the endpoint, not separators to escape.
func escapePath(p string) string {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

type contentsResponse struct {
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
	SHA      string `json:"sha"`
}

// GetFile reads a file on a branch/ref through the Contents API. A missing
// file returns found=false and no error.
func (c *Client) GetFile(ctx context.Context, repo, path, ref string) (content []byte, sha string, found bool, err error) {
	endpoint := repoPath(repo) + "/contents/" + escapePath(path)
	if strings.TrimSpace(ref) != "" {
		endpoint += "?ref=" + url.QueryEscape(ref)
	}
	resp, err := c.send(ctx, http.MethodGet, endpoint, nil, "")
	if err != nil {
		return nil, "", false, err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, "", false, nil
	}
	var out contentsResponse
	if err := decode(resp, &out); err != nil {
		return nil, "", false, err
	}
	if out.Encoding != "" && out.Encoding != "base64" {
		return nil, out.SHA, true, fmt.Errorf("github: unsupported contents encoding %q", out.Encoding)
	}
	raw, derr := base64.StdEncoding.DecodeString(strings.ReplaceAll(out.Content, "\n", ""))
	if derr != nil {
		return nil, out.SHA, true, fmt.Errorf("github: decode contents: %w", derr)
	}
	return raw, out.SHA, true, nil
}

type putFileRequest struct {
	Message string `json:"message"`
	Content string `json:"content"`
	Branch  string `json:"branch,omitempty"`
	SHA     string `json:"sha,omitempty"`
}

// PutFile creates or updates a file on branch using the Contents API. If sha is
// provided the write is conditional; a concurrent update returns HTTP 409/422.
func (c *Client) PutFile(ctx context.Context, repo, path, branch, message string, content []byte, sha string) error {
	if strings.TrimSpace(message) == "" {
		message = "chore: update " + path
	}
	req := putFileRequest{
		Message: message,
		Content: base64.StdEncoding.EncodeToString(content),
		Branch:  branch,
		SHA:     sha,
	}
	resp, err := c.send(ctx, http.MethodPut, repoPath(repo)+"/contents/"+escapePath(path), req, "")
	if err != nil {
		return err
	}
	return decode(resp, nil)
}

type gitRefResponse struct {
	Object struct {
		SHA string `json:"sha"`
	} `json:"object"`
}

// EnsureBranch creates branch from base when it does not exist. An existing
// branch (or a concurrent create race returning 422) is not an error.
func (c *Client) EnsureBranch(ctx context.Context, repo, branch, base string) error {
	if strings.TrimSpace(branch) == "" {
		return fmt.Errorf("github: branch is required")
	}
	getRef := func(name string) (string, bool, error) {
		endpoint := repoPath(repo) + "/git/ref/heads/" + escapePath(name)
		resp, err := c.send(ctx, http.MethodGet, endpoint, nil, "")
		if err != nil {
			return "", false, err
		}
		if resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			return "", false, nil
		}
		var out gitRefResponse
		if err := decode(resp, &out); err != nil {
			return "", false, err
		}
		return out.Object.SHA, true, nil
	}
	if _, found, err := getRef(branch); err != nil || found {
		return err
	}
	if strings.TrimSpace(base) == "" {
		info, err := c.GetRepo(ctx, repo)
		if err != nil {
			return err
		}
		base = info.DefaultBranch
	}
	sha, found, err := getRef(base)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("github: base branch %q not found", base)
	}
	payload := map[string]string{"ref": "refs/heads/" + branch, "sha": sha}
	resp, err := c.send(ctx, http.MethodPost, repoPath(repo)+"/git/refs", payload, "")
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnprocessableEntity {
		resp.Body.Close()
		return nil // created concurrently
	}
	return decode(resp, nil)
}
