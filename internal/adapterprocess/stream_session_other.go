//go:build !linux

package adapterprocess

func validControllerStreamRoot(string) bool { return false }
