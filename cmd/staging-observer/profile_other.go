//go:build !linux

package main

import "os"

func openObserverFile(path string) (*os.File, error) {
	return os.Open(path)
}
