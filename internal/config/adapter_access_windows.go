package config

import (
	"errors"
	"io/fs"
	"os"

	"github.com/amibamae/gameserver-controller/internal/winfileacl"
)

func checkAdapterMode(fs.FileInfo) error {
	return nil // Windows checks the actual ACL on the opened handle below.
}

func checkOpenedAdapterPermissions(file *os.File, before fs.FileInfo) error {
	after, err := file.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		return errors.New("must be a regular file, not a symlink")
	}
	if err := winfileacl.Check(file, winfileacl.TrustedWrites); err != nil {
		return errors.New("must not be writable by group or others")
	}
	return nil
}
