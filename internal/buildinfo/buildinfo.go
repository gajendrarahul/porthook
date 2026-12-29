// Package buildinfo identifies the product and the running build.
package buildinfo

import (
	"runtime"
	"runtime/debug"
)

// Name is the name of the product, its binary and its configuration directory.
const Name = "porthook"

// Release builds set these with -ldflags "-X".
var (
	version string
	commit  string
	date    string
)

// Info describes a build. Commit and Date are empty when unknown.
type Info struct {
	Version  string `json:"version"`
	Commit   string `json:"commit"`
	Date     string `json:"date"`
	Go       string `json:"go"`
	Platform string `json:"platform"`
}

// Read returns details of the running binary. Values set at link time win over
// those the Go toolchain embeds.
func Read() Info {
	bi, _ := debug.ReadBuildInfo()
	return resolve(Info{
		Version:  version,
		Commit:   commit,
		Date:     date,
		Go:       runtime.Version(),
		Platform: runtime.GOOS + "/" + runtime.GOARCH,
	}, bi)
}

func resolve(info Info, bi *debug.BuildInfo) Info {
	if bi != nil {
		if info.Version == "" && bi.Main.Version != "(devel)" {
			info.Version = bi.Main.Version
		}
		for _, s := range bi.Settings {
			// vcs.time is the commit time, not the build time, so it is not
			// used for Date.
			if s.Key == "vcs.revision" && info.Commit == "" {
				info.Commit = s.Value
			}
		}
	}
	if info.Version == "" {
		info.Version = "dev"
	}
	return info
}
