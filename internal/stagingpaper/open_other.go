//go:build !linux && !darwin && !freebsd

package stagingpaper

import "os"

func openArtifactFile(root *os.Root, path string) (*os.File, error) {
	return root.Open(path)
}
