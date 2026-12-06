package main

import (
	"fmt"
	"runtime/debug"
	"strings"
)

// unknownBuildValue stands in for a build fact the binary does not carry,
// for example the source revision of a binary built outside a VCS checkout.
const unknownBuildValue = "unknown"

// versionText reports the build identity followed by the source commit and
// Go toolchain recorded in the binary, as docs/RELEASING.md item 5 requires.
// The first line stays the bare build identity so existing readers of that
// line keep working.
func versionText(info *debug.BuildInfo, ok bool) string {
	goVersion, revision, modified := unknownBuildValue, unknownBuildValue, unknownBuildValue
	if ok && info != nil {
		goVersion = valueOrUnknown(info.GoVersion)
		revision = valueOrUnknown(buildSetting(info, "vcs.revision"))
		modified = valueOrUnknown(buildSetting(info, "vcs.modified"))
	}
	var b strings.Builder
	fmt.Fprintln(&b, buildIdentity)
	fmt.Fprintln(&b, "go:", goVersion)
	fmt.Fprintln(&b, "vcs.revision:", revision)
	fmt.Fprintln(&b, "vcs.modified:", modified)
	return b.String()
}

func buildSetting(info *debug.BuildInfo, key string) string {
	for _, setting := range info.Settings {
		if setting.Key == key {
			return setting.Value
		}
	}
	return ""
}

func valueOrUnknown(value string) string {
	if value == "" {
		return unknownBuildValue
	}
	return value
}
