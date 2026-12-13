//go:build windows && amd64

package config

// AppVersion holds the application semantic version. It can be overridden at link time via:
// -ldflags="-X soide/internal/config.AppVersion=x.y.z"
var AppVersion = "0.1.0"
