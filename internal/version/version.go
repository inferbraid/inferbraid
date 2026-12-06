// Package version exposes build-time metadata for the InferBraid binary.
package version

// Version is injected by -ldflags at build time.
var Version = "dev"

// String returns the human-readable version.
func String() string {
	if Version == "" {
		return "dev"
	}
	return Version
}
