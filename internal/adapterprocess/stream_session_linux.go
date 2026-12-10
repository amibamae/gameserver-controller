//go:build linux

package adapterprocess

import (
	"os"
	"path/filepath"
	"syscall"
)

// The caller must choose a trusted parent so that another user cannot replace
// this directory between validating it and opening the pathname socket.
func validControllerStreamRoot(root string) bool {
	if !filepath.IsAbs(root) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return false
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}
