package github

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Artifact is one Actions artifact from the repository artifact listing.
type Artifact struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	SizeInBytes int64     `json:"size_in_bytes"`
	Expired     bool      `json:"expired"`
	CreatedAt   time.Time `json:"created_at"`
	WorkflowRun struct {
		ID         int64  `json:"id"`
		HeadBranch string `json:"head_branch"`
		HeadSHA    string `json:"head_sha"`
		Event      string `json:"event"`
	} `json:"workflow_run"`
}

// ListArtifacts returns artifacts created at or after since, newest first, up
// to max. The listing is paginated and stops once a page falls before since.
func (c *Client) ListArtifacts(ctx context.Context, repo string, since time.Time, max int) ([]Artifact, error) {
	if max <= 0 {
		max = 300
	}
	const perPage = 100
	var out []Artifact
	for page := 1; page <= 10 && len(out) < max; page++ {
		values := url.Values{}
		values.Set("per_page", strconv.Itoa(perPage))
		values.Set("page", strconv.Itoa(page))
		resp, err := c.send(ctx, http.MethodGet, repoPath(repo)+"/actions/artifacts?"+values.Encode(), nil, "")
		if err != nil {
			return nil, err
		}
		var body struct {
			TotalCount int        `json:"total_count"`
			Artifacts  []Artifact `json:"artifacts"`
		}
		if err := decodeLimit(resp, &body, 8<<20); err != nil {
			return nil, err
		}
		reachedSince := false
		for _, a := range body.Artifacts {
			if !a.CreatedAt.IsZero() && a.CreatedAt.Before(since) {
				reachedSince = true
				continue
			}
			out = append(out, a)
		}
		if reachedSince || len(body.Artifacts) < perPage || len(out) >= body.TotalCount {
			break
		}
	}
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
}

// DownloadArtifact downloads an artifact zip bounded to maxBytes. GitHub
// answers the API path with a short-lived signed redirect; the API token must
// not be forwarded to that URL, so redirects are followed manually without the
// Authorization header.
func (c *Client) DownloadArtifact(ctx context.Context, repo string, artifactID int64, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = 5 << 20
	}
	path := fmt.Sprintf("%s/actions/artifacts/%d/zip", repoPath(repo), artifactID)
	resp, err := c.send(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return readArtifactBody(resp, maxBytes)
	}
	location := resp.Header.Get("Location")
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if location == "" {
		return nil, &APIError{Status: resp.StatusCode, Method: http.MethodGet, Path: path, Message: "artifact redirect without Location"}
	}
	for hop := 0; hop < 4; hop++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
		if err != nil {
			return nil, fmt.Errorf("github: artifact download: %w", err)
		}
		req.Header.Set("User-Agent", "opencode-ci")
		signed, err := c.HTTP.Do(req)
		if err != nil {
			return nil, fmt.Errorf("github: artifact download: %w", err)
		}
		if signed.StatusCode >= 300 && signed.StatusCode < 400 {
			next := signed.Header.Get("Location")
			_, _ = io.Copy(io.Discard, io.LimitReader(signed.Body, 4096))
			signed.Body.Close()
			if next == "" {
				return nil, fmt.Errorf("github: artifact download redirect without Location")
			}
			location = next
			continue
		}
		return readArtifactBody(signed, maxBytes)
	}
	return nil, fmt.Errorf("github: artifact download: too many redirects")
}

func readArtifactBody(resp *http.Response, maxBytes int64) ([]byte, error) {
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("github: read artifact: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, &APIError{Status: resp.StatusCode, Method: http.MethodGet, Path: resp.Request.URL.Path, Message: msg}
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("github: artifact larger than %d bytes", maxBytes)
	}
	return data, nil
}
