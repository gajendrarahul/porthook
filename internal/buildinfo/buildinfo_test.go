package buildinfo

import (
	"runtime/debug"
	"testing"
)

func TestResolve(t *testing.T) {
	embedded := &debug.BuildInfo{
		Main:     debug.Module{Version: "v0.2.0"},
		Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abc123"}},
	}
	tests := []struct {
		name string
		in   Info
		bi   *debug.BuildInfo
		want Info
	}{
		{"nothing known", Info{}, nil, Info{Version: "dev"}},
		{"devel build", Info{}, &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, Info{Version: "dev"}},
		{"embedded", Info{}, embedded, Info{Version: "v0.2.0", Commit: "abc123"}},
		{"link-time values win", Info{Version: "v1.0.0", Commit: "def456", Date: "2026-01-01"}, embedded,
			Info{Version: "v1.0.0", Commit: "def456", Date: "2026-01-01"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolve(tt.in, tt.bi); got != tt.want {
				t.Errorf("resolve() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
