// Package version holds build metadata injected via -ldflags.
package version

// Version is overridden at build time:
//
//	go build -ldflags "-X github.com/woniuxiaodidi234-bit/nettest/internal/version.Version=v0.1.0"
var Version = "dev"

// Repo is the GitHub repository ("owner/name") whose release this build
// belongs to, or "" for other builds. scripts/build-release.sh sets it from
// RELEASE_REPO; the programs then print and show that release's line.sh
// (docs/07 section 3).
var Repo = ""
