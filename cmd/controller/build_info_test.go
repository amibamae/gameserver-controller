package main

import (
	"runtime/debug"
	"testing"
)

func TestVersionTextReportsTheRecordedBuild(t *testing.T) {
	info := &debug.BuildInfo{GoVersion: "go1.27.4", Settings: []debug.BuildSetting{
		{Key: "-trimpath", Value: "true"},
		{Key: "vcs.revision", Value: "360d5feb57a0c0ffee"},
		{Key: "vcs.modified", Value: "false"},
	}}
	const want = "gameserver-controller-runtime-v1\ngo: go1.27.4\nvcs.revision: 360d5feb57a0c0ffee\nvcs.modified: false\n"
	if got := versionText(info, true); got != want {
		t.Fatalf("versionText = %q, want %q", got, want)
	}
}

func TestVersionTextMarksMissingBuildFactsUnknown(t *testing.T) {
	const allUnknown = "gameserver-controller-runtime-v1\ngo: unknown\nvcs.revision: unknown\nvcs.modified: unknown\n"
	tests := []struct {
		name string
		info *debug.BuildInfo
		ok   bool
		want string
	}{
		{"no build info", nil, false, allUnknown},
		{"build info not ok", &debug.BuildInfo{GoVersion: "go1.27.4"}, false, allUnknown},
		{"nil build info reported ok", nil, true, allUnknown},
		{"no vcs settings", &debug.BuildInfo{GoVersion: "go1.27.4"}, true,
			"gameserver-controller-runtime-v1\ngo: go1.27.4\nvcs.revision: unknown\nvcs.modified: unknown\n"},
		{"empty values", &debug.BuildInfo{Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: ""}, {Key: "vcs.modified", Value: ""}}}, true, allUnknown},
		{"dirty checkout", &debug.BuildInfo{GoVersion: "go1.27.4", Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "abc123"}, {Key: "vcs.modified", Value: "true"}}}, true,
			"gameserver-controller-runtime-v1\ngo: go1.27.4\nvcs.revision: abc123\nvcs.modified: true\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := versionText(tt.info, tt.ok); got != tt.want {
				t.Fatalf("versionText = %q, want %q", got, tt.want)
			}
		})
	}
}
