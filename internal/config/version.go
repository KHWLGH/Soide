//go:build windows && amd64

package config

const (
	RepoURL          = "https://github.com/KHWLGH/Soide"
	ReleasesURL      = "https://github.com/KHWLGH/Soide/releases"
	LatestReleaseAPI = "https://api.github.com/repos/KHWLGH/Soide/releases/latest"
)

// AppVersion holds the application semantic version. It can be overridden at link time via:
// -ldflags="-X soide/internal/config.AppVersion=x.y.z"
var AppVersion = "0.1.0"
