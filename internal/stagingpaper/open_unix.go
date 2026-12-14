//go:build linux || darwin || freebsd

package stagingpaper

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func openArtifactFile(root *os.Root, path string) (*os.File, error) {
	// Resolve the parent inside the pinned root. Use a single final component
	// with openat so a raced symlink cannot be followed by os.Root.OpenFile.
	dir, err := root.OpenFile(filepath.Dir(path), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer dir.Close()

	flags := unix.O_RDONLY | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Openat(int(dir.Fd()), filepath.Base(path), flags, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}
