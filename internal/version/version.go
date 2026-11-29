// Package version holds build information, set with -ldflags at release time.
package version

var (
	// Version is the release version, e.g. "0.1.0".
	Version = "0.0.0-dev"
	// Commit is the git commit the binary was built from.
	Commit = "unknown"
)
