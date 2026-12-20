package autofix

import (
	"context"
	"errors"
	"fmt"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// Store persists the state document. Load returns an empty state and an empty
// revision when none exists; Save returns a conflict error that callers retry.
type Store interface {
	Load(ctx context.Context, repo string) (State, string, error)
	Save(ctx context.Context, repo string, st State, revision string) error
}

// BranchStore stores state in a JSON file on a dedicated branch through the
// Contents API. The branch is never checked out into the model workspace.
type BranchStore struct {
	Client     *github.Client
	Branch     string
	Path       string
	BaseBranch string
}

// NewBranchStore builds the default store.
func NewBranchStore(client *github.Client) *BranchStore {
	return &BranchStore{
		Client:     client,
		Branch:     DefaultBranch,
		Path:       DefaultPath,
		BaseBranch: "main",
	}
}

// Load reads and decodes the state file.
func (s *BranchStore) Load(ctx context.Context, repo string) (State, string, error) {
	if s.Client == nil {
		return NewState(), "", errors.New("autofix: nil GitHub client")
	}
	branch := s.Branch
	if branch == "" {
		branch = DefaultBranch
	}
	path := s.Path
	if path == "" {
		path = DefaultPath
	}
	if err := s.Client.EnsureBranch(ctx, repo, branch, s.BaseBranch); err != nil {
		return NewState(), "", err
	}
	raw, sha, found, err := s.Client.GetFile(ctx, repo, path, branch)
	if err != nil {
		return NewState(), "", err
	}
	if !found {
		return NewState(), "", nil
	}
	st, err := ParseState(raw)
	if err != nil {
		return NewState(), sha, fmt.Errorf("autofix: parse state %s@%s: %w", path, branch, err)
	}
	return st, sha, nil
}

// Save encodes and writes the state file.
func (s *BranchStore) Save(ctx context.Context, repo string, st State, revision string) error {
	if s.Client == nil {
		return errors.New("autofix: nil GitHub client")
	}
	branch := s.Branch
	if branch == "" {
		branch = DefaultBranch
	}
	path := s.Path
	if path == "" {
		path = DefaultPath
	}
	raw, err := st.Marshal()
	if err != nil {
		return err
	}
	return s.Client.PutFile(ctx, repo, path, branch, "chore(autofix): record state", raw, revision)
}

// IsConflict reports whether err is a Contents-API concurrent-write conflict.
func IsConflict(err error) bool {
	return github.IsStatus(err, 409) || github.IsStatus(err, 422)
}

// Update loads state, runs fn, and saves with retry on concurrent writes.
// fn reports whether it changed state; an unchanged state is not rewritten.
func Update(ctx context.Context, store Store, repo string, attempts int, fn func(*State) (bool, error)) (State, error) {
	if attempts <= 0 {
		attempts = 5
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		st, rev, err := store.Load(ctx, repo)
		if err != nil {
			return State{}, err
		}
		changed, err := fn(&st)
		if err != nil {
			return State{}, err
		}
		if !changed {
			return st, nil
		}
		if err := store.Save(ctx, repo, st, rev); err != nil {
			if IsConflict(err) {
				lastErr = err
				continue
			}
			return State{}, err
		}
		return st, nil
	}
	if lastErr == nil {
		lastErr = errors.New("autofix: state update conflict")
	}
	return State{}, lastErr
}
