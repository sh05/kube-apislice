package version

import (
	"fmt"
	"runtime"
)

// These variables are populated at build time via -ldflags.
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// Info describes build metadata reported by CLI and operator binaries.
type Info struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	Date      string `json:"date"`
	GoVersion string `json:"goVersion"`
}

// Get returns the current build metadata.
func Get() Info {
	return Info{
		Version:   Version,
		Commit:    Commit,
		Date:      Date,
		GoVersion: runtime.Version(),
	}
}

// String formats build metadata as a single human-readable line.
func String() string {
	info := Get()
	return fmt.Sprintf("%s (commit=%s date=%s go=%s)", info.Version, info.Commit, info.Date, info.GoVersion)
}
