// Package version carries build-time identity for the opencode-ci binary.
package version

import "runtime/debug"

// These are overridden at build time with:
//
//	go build -ldflags "-X github.com/Cairnstew-Projects/opencode-ci/internal/version.Version=v0.1.0 \
//	                    -X github.com/Cairnstew-Projects/opencode-ci/internal/version.Commit=$(git rev-parse --short HEAD)"
var (
	Version = "dev"
	Commit  = "unknown"
	Date    = "unknown"
)

// Info returns the human-readable version string and, when the binary was
// installed through `go install` without ldflags, falls back to the module
// build info.
func Info() (version, commit, date string) {
	v, c, d := Version, Commit, Date
	if v == "dev" {
		if bi, ok := debug.ReadBuildInfo(); ok {
			for _, s := range bi.Settings {
				switch s.Key {
				case "vcs.revision":
					if c == "unknown" && len(s.Value) >= 7 {
						c = s.Value[:7]
					}
				case "vcs.time":
					if d == "unknown" {
						d = s.Value
					}
				}
			}
			if bi.Main.Version != "" && bi.Main.Version != "(devel)" {
				v = bi.Main.Version
			}
		}
	}
	return v, c, d
}
