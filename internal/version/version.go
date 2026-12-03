package version

import (
	"fmt"
	"runtime"
)

// Build metadata stamped via -ldflags during release or source builds:
//
//	-s -w -X github.com/zulandar/pebble/internal/version.Version=...
//	-X github.com/zulandar/pebble/internal/version.Commit=...
//	-X github.com/zulandar/pebble/internal/version.Date=...
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// Info describes the compiled pb binary version metadata.
type Info struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Date    string `json:"date"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

// Current returns the build metadata for the running binary.
func Current() Info {
	return Info{
		Version: Version,
		Commit:  Commit,
		Date:    Date,
		OS:      runtime.GOOS,
		Arch:    runtime.GOARCH,
	}
}

// String formats version info as `pb <version> (<commit>, <date>, <os>/<arch>)`.
func (i Info) String() string {
	return fmt.Sprintf("pb %s (%s, %s, %s/%s)", i.Version, i.Commit, i.Date, i.OS, i.Arch)
}
