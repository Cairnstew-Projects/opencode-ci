// Package network implements deterministic, read-only status checks and
// metrics for the Cairnstew-Projects automation network.
//
// The network inventory is derived from repo-connect.toml (the org pub/sub
// manifest) the same way scripts/repo-list.sh derives it: subscribers of every
// topic in manifest order plus the control repository, deduplicated
// case-insensitively. Nothing in this package mutates GitHub state.
package network

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
)

// Manifest is the subset of repo-connect.toml the network inventory needs.
type Manifest struct {
	Org    string
	Topics []Topic
}

// Topic is one repo-connect event topic and its subscriber repositories.
type Topic struct {
	Name        string
	Subscribers []string
}

// LoadManifest reads a repo-connect.toml file.
func LoadManifest(path string) (*Manifest, error) {
	data, err := safeio.ReadFile(path, safeio.MaxConfigBytes)
	if err != nil {
		return nil, fmt.Errorf("network: read manifest %s: %w", path, err)
	}
	m, err := ParseManifest(string(data))
	if err != nil {
		return nil, fmt.Errorf("network: parse manifest %s: %w", path, err)
	}
	return m, nil
}

// InventoryOptions selects the repositories to report on.
type InventoryOptions struct {
	// Topic limits subscribers to one topic. An unknown topic is an error.
	Topic string
	// Control is the control repository (default "<org>/opencode-ci").
	Control string
	// IncludeControl overrides the default: control is included unless a
	// topic filter is set (matching scripts/repo-list.sh).
	IncludeControl *bool
	// Extra repositories are appended after the manifest subscribers.
	Extra []string
}

// Repositories resolves the org repository inventory deterministically:
// subscribers of the selected topics in manifest order (deduplicated
// case-insensitively), then the control repository, then explicit extras.
func Repositories(m *Manifest, o InventoryOptions) ([]string, error) {
	if m == nil || strings.TrimSpace(m.Org) == "" {
		return nil, errors.New("network: manifest has no org")
	}
	org := strings.TrimSpace(m.Org)
	topics := m.Topics
	if o.Topic != "" {
		var matched []Topic
		for _, t := range topics {
			if t.Name == o.Topic {
				matched = append(matched, t)
			}
		}
		if len(matched) == 0 {
			return nil, fmt.Errorf("network: topic %q not in manifest", o.Topic)
		}
		topics = matched
	}
	includeControl := o.Topic == ""
	if o.IncludeControl != nil {
		includeControl = *o.IncludeControl
	}
	control := strings.TrimSpace(o.Control)
	if control == "" {
		control = org + "/opencode-ci"
	}

	var repos []string
	seen := map[string]struct{}{}
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		if !strings.Contains(raw, "/") {
			raw = org + "/" + raw
		}
		key := strings.ToLower(raw)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		repos = append(repos, raw)
	}
	for _, t := range topics {
		for _, sub := range t.Subscribers {
			add(sub)
		}
	}
	if includeControl {
		add(control)
	}
	for _, extra := range o.Extra {
		add(extra)
	}
	return repos, nil
}
