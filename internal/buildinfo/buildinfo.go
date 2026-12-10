// Package buildinfo tells which kilerstack build is running.
package buildinfo

import "runtime/debug"

// version is set at build time: go build -ldflags "-X github.com/kilerstack/kilerstack/internal/buildinfo.version=v1.2.3".
var version = ""

// Version is the version set at build time, or the git commit that Go recorded, or "dev".
func Version() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		rev, dirty := "", false
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.modified":
				dirty = s.Value == "true"
			}
		}
		if len(rev) > 12 {
			rev = rev[:12]
		}
		if rev != "" {
			if dirty {
				rev += "-dirty"
			}
			return rev
		}
	}
	return "dev"
}
