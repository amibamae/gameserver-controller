package controllersetup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

// errDaemonReload is the cause ApplyInstallBundle reports when systemd fails
// to reload the installed unit files.
var errDaemonReload = errors.New("systemd daemon reload failed")

// installJournal records every host change one ApplyInstallBundle call makes,
// so a failed apply can undo all of them, newest first: it restores the
// ownership of paths that existed before, removes the files and directories
// it created, reloads systemd again if it had reloaded it, and finally removes
// a service account it created. It never removes anything it did not create.
// Directories are removed with os.Remove, so a created directory that gained
// other content is kept and reported instead of being deleted with it.
type installJournal struct {
	operations     InstallerHost
	steps          []undoStep
	accountCreated bool
	reloaded       bool
}

type undoKind int

const (
	undoFile undoKind = iota
	undoDirectory
	undoOwnership
)

// undoStep is one recorded host change. Owner and group hold the previous
// ownership of an undoOwnership step.
type undoStep struct {
	kind  undoKind
	path  string
	owner string
	group string
}

func (j *installJournal) createdFile(path string) {
	j.steps = append(j.steps, undoStep{kind: undoFile, path: path})
}

func (j *installJournal) createdDirectory(path string) {
	j.steps = append(j.steps, undoStep{kind: undoDirectory, path: path})
}

// chownExisting changes the ownership of a path that existed before this
// apply. It first records the previous owner and group when they differ, so
// a rollback can restore them.
func (j *installJournal) chownExisting(ctx context.Context, path, owner, group string) error {
	previousOwner, previousGroup, err := j.operations.Ownership(ctx, path)
	if err != nil {
		return err
	}
	if previousOwner != owner || previousGroup != group {
		j.steps = append(j.steps, undoStep{kind: undoOwnership, path: path, owner: previousOwner, group: previousGroup})
	}
	return j.operations.Chown(ctx, path, owner, group)
}

// rollback undoes every recorded change, even after ctx is canceled, and
// returns the apply failure. When an undo step fails, the error names each
// change that is still on the host.
func (j *installJournal) rollback(ctx context.Context, cause error) error {
	ctx = context.WithoutCancel(ctx)
	var failures []string
	for i := len(j.steps) - 1; i >= 0; i-- {
		if err := j.undo(ctx, j.steps[i]); err != nil {
			failures = append(failures, err.Error())
		}
	}
	failures = append(failures, j.undoHostState(ctx)...)
	if len(failures) > 0 {
		return fmt.Errorf("%s; rollback incomplete: %s", cause.Error(), strings.Join(failures, "; "))
	}
	if errors.Is(cause, errDaemonReload) {
		return errors.New(cause.Error() + "; newly installed files were removed")
	}
	return cause
}

func (j *installJournal) undo(ctx context.Context, step undoStep) error {
	switch step.kind {
	case undoOwnership:
		if err := j.operations.Chown(ctx, step.path, step.owner, step.group); err != nil {
			return fmt.Errorf("restore ownership of %s failed", step.path)
		}
	case undoDirectory:
		if err := removeCreated(step.path); err != nil {
			return fmt.Errorf("remove created directory %s failed", step.path)
		}
	default:
		if err := removeCreated(step.path); err != nil {
			return fmt.Errorf("remove installed file %s failed", step.path)
		}
	}
	return nil
}

// undoHostState reloads systemd so it forgets removed unit files, then
// removes a service account this apply created, after everything it owned.
func (j *installJournal) undoHostState(ctx context.Context) []string {
	var failures []string
	if j.reloaded {
		if err := j.operations.DaemonReload(ctx); err != nil {
			failures = append(failures, "reload systemd after removing installed files failed")
		}
	}
	if j.accountCreated {
		if err := j.operations.RemoveServiceAccount(ctx, serviceAccount); err != nil {
			failures = append(failures, "remove created service account "+serviceAccount+" failed")
		}
	}
	return failures
}

// removeCreated removes one path this apply created. A path that is already
// gone needs no undo.
func removeCreated(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
