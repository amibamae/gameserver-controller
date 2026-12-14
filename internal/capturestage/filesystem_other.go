//go:build !windows

package capturestage

import "os"

func mkdirCaptureRoot(path string) error {
	return os.MkdirAll(path, 0700)
}

func privateDirectory(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 && privateCaptureMode(info.Mode())
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close() // report the durability error from Sync
	return dir.Sync()
}

func privateCaptureMode(mode os.FileMode) bool {
	return mode.Perm()&0077 == 0
}

func privateCaptureHandle(*os.File) bool {
	return true // Unix permission bits were checked before opening
}
