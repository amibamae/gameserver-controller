//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// lockFile takes an exclusive lock that lasts until every process sharing
// the open file has ended.
func lockFile(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lock -dir: %w", err)
	}
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return file, nil
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		err = errInUse
	} else {
		err = fmt.Errorf("lock -dir: %w", err)
	}
	return nil, errors.Join(err, file.Close())
}

func shareLock(command *exec.Cmd, lock *os.File) {
	command.ExtraFiles = []*os.File{lock}
}
