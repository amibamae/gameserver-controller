package stagingpaper

import (
	"os"
	"path/filepath"
	"syscall"
)

func openArtifactFile(root *os.Root, path string) (*os.File, error) {
	// Resolve the parent inside the pinned root. Use a single final component
	// with openat so a raced symlink cannot be followed by os.Root.OpenFile.
	dir, err := root.OpenFile(filepath.Dir(path), syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer dir.Close()

	flags := syscall.O_RDONLY | syscall.O_NONBLOCK | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fd, err := syscall.Openat(int(dir.Fd()), filepath.Base(path), flags, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}
