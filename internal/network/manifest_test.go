package network

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
)

const sampleManifest = `# comment with "quotes" and [tricky]
org = "Cairnstew-Projects"

[[topics]]
name = "upstream.issue.changed"
subscribers = [
  "tickerkit",
  "ticker-ml",
  "nixos-config",
]
schema = { type = "object", required = ["upstream", "issue"], properties = { upstream = { type = "string", pattern = "^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$" } } }

[[topics]]
name = "repo.released"
subscribers = ["tickerkit", "Cairnstew-Projects.github.io"]
schema = { type = "object", required = ["tag", "url"] }
`

func TestParseManifestSample(t *testing.T) {
	m, err := ParseManifest(sampleManifest)
	if err != nil {
		t.Fatal(err)
	}
	if m.Org != "Cairnstew-Projects" {
		t.Fatalf("org = %q", m.Org)
	}
	if len(m.Topics) != 2 {
		t.Fatalf("topics = %d", len(m.Topics))
	}
	if m.Topics[0].Name != "upstream.issue.changed" ||
		!reflect.DeepEqual(m.Topics[0].Subscribers, []string{"tickerkit", "ticker-ml", "nixos-config"}) {
		t.Fatalf("topic 0 = %+v", m.Topics[0])
	}
	if m.Topics[1].Name != "repo.released" ||
		!reflect.DeepEqual(m.Topics[1].Subscribers, []string{"tickerkit", "Cairnstew-Projects.github.io"}) {
		t.Fatalf("topic 1 = %+v", m.Topics[1])
	}
}

func TestParseManifestRepoFile(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "repo-connect.toml"))
	if err != nil {
		t.Skipf("repo-connect.toml not present: %v", err)
	}
	m, err := ParseManifest(string(data))
	if err != nil {
		t.Fatalf("real manifest failed to parse: %v", err)
	}
	if m.Org != "Cairnstew-Projects" || len(m.Topics) == 0 {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	repos, err := Repositories(m, InventoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Cairnstew-Projects/tickerkit",
		"Cairnstew-Projects/ticker-ml",
		"Cairnstew-Projects/ticker-news-signals",
		"Cairnstew-Projects/researcher-python",
		"Cairnstew-Projects/Cairnstew-Projects.github.io",
		"Cairnstew-Projects/paper-handler",
		"Cairnstew-Projects/nixos-config",
		"Cairnstew-Projects/spotify-toolkit",
		"Cairnstew-Projects/opencode-ci",
	}
	if !reflect.DeepEqual(repos, want) {
		t.Fatalf("repos = %v\nwant %v", repos, want)
	}
}

func TestRepositoriesInventoryOptions(t *testing.T) {
	m, err := ParseManifest(sampleManifest)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Repositories(m, InventoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Deduplicated across topics, control appended last.
	want := []string{
		"Cairnstew-Projects/tickerkit",
		"Cairnstew-Projects/ticker-ml",
		"Cairnstew-Projects/nixos-config",
		"Cairnstew-Projects/Cairnstew-Projects.github.io",
		"Cairnstew-Projects/opencode-ci",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}

	topicOnly, err := Repositories(m, InventoryOptions{Topic: "repo.released"})
	if err != nil {
		t.Fatal(err)
	}
	wantTopic := []string{"Cairnstew-Projects/tickerkit", "Cairnstew-Projects/Cairnstew-Projects.github.io"}
	if !reflect.DeepEqual(topicOnly, wantTopic) {
		t.Fatalf("topic only = %v want %v", topicOnly, wantTopic)
	}

	withControl := true
	both, err := Repositories(m, InventoryOptions{Topic: "repo.released", IncludeControl: &withControl, Extra: []string{"other/repo", "tickerkit"}})
	if err != nil {
		t.Fatal(err)
	}
	wantBoth := []string{
		"Cairnstew-Projects/tickerkit",
		"Cairnstew-Projects/Cairnstew-Projects.github.io",
		"Cairnstew-Projects/opencode-ci",
		"other/repo",
	}
	if !reflect.DeepEqual(both, wantBoth) {
		t.Fatalf("both = %v want %v", both, wantBoth)
	}
}

func TestRepositoriesRejectsUnknownTopicAndMissingOrg(t *testing.T) {
	m, err := ParseManifest(sampleManifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Repositories(m, InventoryOptions{Topic: "nope"}); err == nil {
		t.Fatal("expected error for unknown topic")
	}
	if _, err := ParseManifest("[[topics]]\nname = \"x\"\n"); err == nil {
		t.Fatal("expected error for missing org")
	}
}

func TestLoadManifestBoundsReadSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repo-connect.toml")
	if err := os.WriteFile(path, []byte(strings.Repeat("#", safeio.MaxConfigBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadManifest(path); !errors.Is(err, safeio.ErrTooLarge) {
		t.Fatalf("oversized manifest error = %v, want ErrTooLarge", err)
	}
}

func TestParseManifestErrors(t *testing.T) {
	for _, src := range []string{
		`org = "x"`,
		"org = \"x\"\n[[topics]]\nname = \"t\"\nsubscribers = [\"a\", 1]",
		"org = \"x\"\n[[topics]]\nname = \"t\"\nsubscribers = [\"a\"",
		"org = \"unterminated",
		"org = \"x\"\nkey = { unbalanced",
	} {
		if src == `org = "x"` {
			// valid: no topics is allowed
			if _, err := ParseManifest(src); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			continue
		}
		if _, err := ParseManifest(src); err == nil {
			t.Fatalf("expected parse error for %q", src)
		}
	}
}
