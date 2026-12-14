//go:build !windows

package config

import (
	"errors"
	"io/fs"
	"os"
)

func checkAdapterMode(info fs.FileInfo) error {
	if info.Mode().Perm()&0o022 != 0 {
		return errors.New("must not be writable by group or others")
	}
	return nil
}

func checkOpenedAdapterPermissions(*os.File, fs.FileInfo) error {
	return nil // the existing Unix mode preflight has already run.
}
