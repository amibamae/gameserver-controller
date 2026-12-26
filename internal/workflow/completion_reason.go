package workflow

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/amibamae/gameserver-controller/internal/store"
)

var (
	errCompletionNotChecked = errors.New("operation completion could not be checked")
	errEvidenceFileAccess   = errors.New("file access failed")
)

// completionNotChecked returns the error to end this run with when a failed
// completion check proves nothing: the run ended, or evidence could not be
// read. The caller then leaves the operation and server records unchanged.
// Every step already succeeded, so the next run repeats the check and calls no
// adapter. A check may have effects of its own, which must be safe to repeat:
// provision's records capacity evidence and backup's sweeps expired staging.
// It returns nil when err must be treated as the check's answer.
func completionNotChecked(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if cause := unreadEvidence(err); cause != nil {
		return fmt.Errorf("%w: %w", errCompletionNotChecked, cause)
	}
	return nil
}

// unreadEvidence returns the fixed cause of err when err proves that a source
// could not be read, and nil for any other error. A record or file that is
// absent was looked up successfully, so it is not a cause. The returned cause
// carries none of err's own text, which may quote an adapter or a path.
func unreadEvidence(err error) error {
	for _, cause := range []error{store.ErrCorruptStore, context.DeadlineExceeded, context.Canceled} {
		if errors.Is(err, cause) {
			return cause
		}
	}
	var access *fs.PathError
	if errors.As(err, &access) && !errors.Is(access, fs.ErrNotExist) {
		return errEvidenceFileAccess
	}
	return nil
}
