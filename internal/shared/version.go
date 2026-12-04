package shared

import (
	"fmt"
	"runtime"
	"strings"
)

// Build-time metadata injected via -ldflags "-X github.com/AwayerCode/ReedHarness/internal/shared.<Var>=...".
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// VersionInfo represents structured build metadata for `reed version`.
type VersionInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	Date      string `json:"date"`
	GoVersion string `json:"goVersion"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
}

// BuildInfo returns normalized build metadata with safe defaults when not injected via -ldflags.
func BuildInfo() VersionInfo {
	v := strings.TrimSpace(Version)
	if v == "" {
		v = "dev"
	}
	c := strings.TrimSpace(Commit)
	if c == "" {
		c = "none"
	}
	d := strings.TrimSpace(Date)
	if d == "" {
		d = "unknown"
	}
	return VersionInfo{
		Version:   v,
		Commit:    c,
		Date:      d,
		GoVersion: runtime.Version(),
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
	}
}

// String renders VersionInfo in a concise single-line human-readable format.
func (v VersionInfo) String() string {
	return fmt.Sprintf("reed %s (commit: %s, date: %s, %s %s/%s)", v.Version, v.Commit, v.Date, v.GoVersion, v.OS, v.Arch)
}
