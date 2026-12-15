package config

import "runtime/debug"

// revision is the commit this binary was built from, set by deploy.sh with
// -ldflags "-X bealhouse/internal/config.revision=…". Empty in any other build.
var revision string

// Revision says which commit is running, so a question about what is live has
// an answer on the box rather than in somebody's memory of the last deploy.
//
// deploy.sh's stamp wins. Otherwise the commit the Go toolchain records itself
// when a binary is built inside a checkout, marked "-dirty" when the tree had
// uncommitted changes; "unknown" for a build with neither, such as `go run`.
func Revision() string {
	if revision != "" {
		return revision
	}

	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	var commit string
	var dirty bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			commit = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if commit == "" {
		return "unknown"
	}
	if len(commit) > 12 {
		commit = commit[:12]
	}
	if dirty {
		commit += "-dirty"
	}
	return commit
}
