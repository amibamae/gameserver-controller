package stagingpaper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
)

var (
	errArtifactUnavailable = errors.New("Paper artifact is unavailable or not a regular file")
	errArtifactChanged     = errors.New("Paper artifact changed while being observed")
	errArtifactLimit       = errors.New("Paper artifact exceeds the observation byte limit")
	errRootUnavailable     = errors.New("Paper artifact root is unavailable or not a directory")
)

type artifactMeasurement struct {
	path   string
	file   os.FileInfo
	digest string
}

func (observer *Observer) measure(ctx context.Context) (map[string]string, error) {
	root, err := openArtifactRoot(observer.root)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	remaining := int64(maxSurveyBytes)
	digests := make(map[string]string, len(observer.artifacts))
	measured := make([]artifactMeasurement, 0, len(observer.artifacts))
	for _, artifact := range observer.artifacts {
		file, err := measureArtifact(ctx, root, artifact.path, min(remaining, maxArtifactBytes))
		if err != nil {
			return nil, err
		}
		remaining -= file.file.Size()
		digests[artifact.id] = file.digest
		measured = append(measured, file)
	}
	if err := recheckMeasurements(ctx, root, observer.root, measured); err != nil {
		return nil, err
	}
	return digests, nil
}

func openArtifactRoot(path string) (*os.Root, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return nil, errRootUnavailable
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, errRootUnavailable
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, errRootUnavailable
	}
	return root, nil
}

func measureArtifact(ctx context.Context, root *os.Root, path string, limit int64) (artifactMeasurement, error) {
	if err := ctx.Err(); err != nil {
		return artifactMeasurement{}, err
	}
	before, err := root.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return artifactMeasurement{}, errArtifactUnavailable
	}
	if before.Size() > limit {
		return artifactMeasurement{}, errArtifactLimit
	}
	file, err := openArtifactFile(root, path)
	if err != nil {
		return artifactMeasurement{}, errArtifactUnavailable
	}
	defer file.Close()
	digest, err := digestStableFile(ctx, file, before)
	if err != nil {
		return artifactMeasurement{}, err
	}
	return artifactMeasurement{path: path, file: before, digest: digest}, nil
}

func digestStableFile(ctx context.Context, file *os.File, before os.FileInfo) (string, error) {
	opened, err := file.Stat()
	if err != nil || !sameArtifact(before, opened) {
		return "", errArtifactChanged
	}
	digest, err := hashArtifact(ctx, file, before.Size())
	if err != nil {
		return "", err
	}
	after, err := file.Stat()
	if err != nil || !sameArtifact(before, after) {
		return "", errArtifactChanged
	}
	return digest, nil
}

func hashArtifact(ctx context.Context, file *os.File, size int64) (string, error) {
	digest := sha256.New()
	reader := cancelableReader{ctx: ctx, reader: io.LimitReader(file, size+1)}
	count, err := io.Copy(digest, reader)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err != nil {
		return "", errArtifactUnavailable
	}
	if count != size {
		return "", errArtifactChanged
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func sameArtifact(before, after os.FileInfo) bool {
	return before.Mode() == after.Mode() && before.Size() == after.Size() &&
		before.ModTime().Equal(after.ModTime()) && os.SameFile(before, after)
}

func recheckMeasurements(ctx context.Context, root *os.Root, path string, measured []artifactMeasurement) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, artifact := range measured {
		info, err := root.Lstat(artifact.path)
		if err != nil || !sameArtifact(artifact.file, info) {
			return errArtifactChanged
		}
	}
	return verifyRootPath(root, path)
}

func verifyRootPath(root *os.Root, path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return errRootUnavailable
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return errRootUnavailable
	}
	return nil
}

type cancelableReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r cancelableReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}
