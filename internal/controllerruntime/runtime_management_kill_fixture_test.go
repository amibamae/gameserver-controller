package controllerruntime

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Files a test and its killable controller process exchange in the fixture
// directory.
const (
	referenceKillRequest = "kill-request.json"
	referenceKillReady   = "kill-ready.json"
	referenceKillReply   = "kill-reply.json"
)

// KillableController is a controller in a child process of the test, over
// the fixture's configuration and store, so the test can kill it.
type KillableController struct {
	child     *exec.Cmd
	directory string
}

// StartKillableController runs helper, a test that calls
// ServeKillableController, in a child process and waits until its controller
// serves. The fixture's own controller must be closed first.
func (f ManagementReferenceFixture) StartKillableController(t *testing.T, ctx context.Context, helper string, request any) KillableController {
	t.Helper()
	if err := referenceWriteJSON(filepath.Join(f.f.dir, referenceKillRequest), request); err != nil {
		t.Fatal(err)
	}
	child, logPath := launchReferenceHelper(t, ctx, f.f, helper)
	t.Cleanup(func() { reapReferenceChild(child) })
	waitReferenceMarker(t, ctx, f.f.dir, referenceKillReady, logPath)
	return KillableController{child: child, directory: f.f.dir}
}

// Kill kills the controller process and returns the reply it had recorded
// with RecordReply, or "" when it was killed before that.
func (k KillableController) Kill(t *testing.T) string {
	t.Helper()
	killReferenceController(t, k.child)
	var reply string
	err := referenceReadJSON(filepath.Join(k.directory, referenceKillReply), &reply)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return reply
}

// KillableHelper is the child process's side of a KillableController.
type KillableHelper struct{ directory string }

// OpenKillableHelper reads the test's request and builds the controller. It
// reports false in a normal test run, where the helper has nothing to do.
func OpenKillableHelper(t *testing.T, request any) (KillableHelper, *Runtime, bool) {
	t.Helper()
	directory := os.Getenv(referenceCrashHelperEnv)
	if directory == "" {
		return KillableHelper{}, nil, false
	}
	if err := referenceReadJSON(filepath.Join(directory, referenceKillRequest), request); err != nil {
		t.Fatal(err)
	}
	return KillableHelper{directory}, buildCrashReferenceController(t, directory), true
}

// Ready tells the test that the controller serves.
func (h KillableHelper) Ready(t *testing.T) {
	t.Helper()
	h.write(t, referenceKillReady, "ready")
}

// RecordReply tells the test what the client was answered before the kill.
func (h KillableHelper) RecordReply(t *testing.T, reply string) {
	t.Helper()
	h.write(t, referenceKillReply, reply)
}

func (h KillableHelper) write(t *testing.T, name, value string) {
	t.Helper()
	if err := referenceWriteJSON(filepath.Join(h.directory, name), value); err != nil {
		t.Fatal(err)
	}
}
