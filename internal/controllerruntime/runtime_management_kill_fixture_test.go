package controllerruntime

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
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
	logPath   string
}

// StartKillableController runs helper, a test that calls
// OpenKillableHelper, in a child process and waits until its controller
// serves. The fixture's own controller must be closed first.
func (f ManagementReferenceFixture) StartKillableController(t *testing.T, ctx context.Context, helper string, request any) KillableController {
	t.Helper()
	if err := referenceWriteJSON(filepath.Join(f.f.dir, referenceKillRequest), request); err != nil {
		t.Fatal(err)
	}
	child, logPath := launchReferenceHelper(t, ctx, f.f, helper)
	t.Cleanup(func() { reapReferenceChild(child) })
	waitReferenceMarker(t, ctx, f.f.dir, referenceKillReady, logPath)
	return KillableController{child: child, directory: f.f.dir, logPath: logPath}
}

// WaitCall waits until the adapters have recorded count calls of capability.
// An adapter records a call before it applies and answers it.
func (k KillableController) WaitCall(t *testing.T, ctx context.Context, capability string, count int) {
	t.Helper()
	category, _, _ := strings.Cut(capability, ".")
	path := filepath.Join(k.directory, category+".jsonl")
	entry := fmt.Sprintf(`{"capability":%q,`, capability)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		data, err := os.ReadFile(path)
		if err == nil && strings.Count(string(data), entry) >= count {
			return
		}
		select {
		case <-ctx.Done():
			log, readErr := os.ReadFile(k.logPath)
			t.Fatalf("the controller never called %s: %v\n%s (%v)", capability, err, log, readErr)
		case <-ticker.C:
		}
	}
}

// Kill kills the controller process and returns the reply it had recorded
// with RecordReply, or "" when it was killed before that.
func (k KillableController) Kill(t *testing.T) string {
	t.Helper()
	killReferenceController(t, k.child, k.logPath)
	var reply string
	err := referenceReadJSON(filepath.Join(k.directory, referenceKillReply), &reply)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return reply
}

// KilledWake is how far a wake was when its controller was killed.
// OperationID is empty if it was not accepted yet. Capability is the call
// whose result was not recorded, or empty between two calls.
type KilledWake struct {
	OperationID string
	Capability  string
	Ended       bool
}

// Moment names the moment of the kill for the report.
func (k KilledWake) Moment() string {
	switch {
	case k.OperationID == "":
		return "before acceptance"
	case k.Ended:
		return "after the end"
	case k.Capability == "":
		return "between calls"
	default:
		return "during " + k.Capability
	}
}

// ReadKilledWake reads the store that a killed controller left behind,
// before another controller recovers it.
func (f ManagementReferenceFixture) ReadKilledWake(t *testing.T) KilledWake {
	t.Helper()
	durable, err := store.OpenBolt(filepath.Join(f.f.dir, "state", "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := durable.Close(); err != nil {
			t.Error(err)
		}
	}()
	server, err := durable.GetLogicalServer(referenceEnvironment, referenceServer)
	if err != nil {
		t.Fatal(err)
	}
	owner := referenceLockOwner(t, durable)
	if owner == "" && server.Record.LifecycleState == protocolstate.ServerDestroyed {
		return KilledWake{}
	}
	if owner == "" {
		return KilledWake{OperationID: server.Record.LastOperationID, Ended: true}
	}
	current, err := durable.GetOperation(owner)
	if err != nil {
		t.Fatal(err)
	}
	return KilledWake{OperationID: owner, Capability: unrecordedCall(current.Record.Steps)}
}

// unrecordedCall is the call of the first step that started and has no
// result.
func unrecordedCall(steps []store.OperationStep) string {
	for _, step := range steps {
		switch step.Status {
		case protocolstate.StepRunning, protocolstate.StepWaiting, protocolstate.StepOutcomeUnknown:
			return step.CapabilityName
		}
	}
	return ""
}

// ExecutionCalls returns the capabilities called on the execution adapter so
// far, in order.
func (f ManagementReferenceFixture) ExecutionCalls(t *testing.T) []string {
	t.Helper()
	var order []string
	for _, call := range referenceCalls(t, f.f.dir, "execution") {
		order = append(order, call.Capability)
	}
	return order
}

// LockOwner returns the operation that holds the reference server's lock, or
// "" when it is free.
func (f ManagementReferenceFixture) LockOwner(t *testing.T, controller *Runtime) string {
	t.Helper()
	return referenceLockOwner(t, controller.Store)
}

func referenceLockOwner(t *testing.T, durable *store.BoltStore) string {
	t.Helper()
	lock, err := durable.GetResourceLock(store.LogicalServerLockScope(referenceEnvironment, referenceServer))
	if errors.Is(err, store.ErrNotFound) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return lock.OperationID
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
