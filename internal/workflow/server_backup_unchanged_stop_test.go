package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// These tests pin what keeping an interrupted read did not change.

// TestStopInAMutatingBackupStepIsNotKept pins that a call that may have changed
// something still waits for reconciliation, and that one which never left the
// controller still fails the backup.
func TestStopInAMutatingBackupStepIsNotKept(t *testing.T) {
	for _, tc := range []struct {
		step       string
		during     protocolstate.ServerState
		generation string
		down       protocolstate.ServerState
	}{
		{backupSaveGameStep, protocolstate.ServerReady, "known", protocolstate.ServerReady},
		{backupStopRuntimeStep, protocolstate.ServerStopping, "known", protocolstate.ServerFailed},
		{backupPrepareStep, protocolstate.ServerBackingUp, "known", protocolstate.ServerStopped},
		{backupDataStepID("capture", "world"), protocolstate.ServerBackingUp, "known", protocolstate.ServerStopped},
		{backupDataStepID("upload", "world"), protocolstate.ServerBackingUp, "known", protocolstate.ServerStopped},
		{backupStartRuntimeStep, protocolstate.ServerStarting, "unknown", protocolstate.ServerFailed},
	} {
		t.Run(tc.step+"/before the call", func(t *testing.T) {
			f := newCrashedBackup(t, true)
			left := f.stopped(t, tc.step, stopBeforeCall)
			f.checkStopped(t, left, tc.step, stoppedState{protocolstate.OperationFailed, protocolstate.StepFailed, 1, tc.down, tc.generation, ""})
			checkInvocationFailed(t, errorCode(left.Error))
		})
		t.Run(tc.step+"/before the reply", func(t *testing.T) {
			f := newCrashedBackup(t, true)
			left := f.stopped(t, tc.step, stopBeforeReply)
			f.checkStopped(t, left, tc.step, stoppedState{protocolstate.OperationReconciling, protocolstate.StepOutcomeUnknown, 1, tc.during, tc.generation, resumedBackupID})
			if code := errorCode(left.Error); code != "core.adapter.outcome_unknown" {
				t.Errorf("code = %s", code)
			}
		})
	}
}

func checkInvocationFailed(t *testing.T, code string) {
	t.Helper()
	if code != "core.adapter.invocation_failed" {
		t.Errorf("failure code = %s", code)
	}
}

// liveFailure fails one step's call while the run goes on.
type liveFailure struct {
	adapterRuntime
	step string
	call func(context.Context) error
}

func (l liveFailure) Invoke(ctx context.Context, adapterID string, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	if request.Params.RequestContext.StepID != l.step {
		return l.adapterRuntime.Invoke(ctx, adapterID, request)
	}
	return adapter.InvokeResponse{}, &adapter.InvocationError{Cause: l.call(ctx)}
}

// TestBackupReadThatFailsWhileTheControllerRunsIsNotKept pins that a
// cancellation or a deadline inside the adapter still fails the backup.
func TestBackupReadThatFailsWhileTheControllerRunsIsNotKept(t *testing.T) {
	for name, cause := range map[string]error{"cancelled by the adapter": context.Canceled, "timed out in the adapter": context.DeadlineExceeded} {
		eachKeptRead(t, func(t *testing.T, plan keptReadPlan, read keptRead) {
			t.Run(name, func(t *testing.T) {
				f := newCrashedBackup(t, plan.resume)
				f.engine.adapters = liveFailure{f.replies, read.step, func(context.Context) error { return cause }}
				failed := f.run(t)
				f.checkStopped(t, failed, read.step, read.failed(1))
				checkInvocationFailed(t, errorCode(failed.Error))
			})
		})
	}
}

// TestBackupReadPastItsStepDeadlineIsNotKept lets the step's own deadline end
// the call.
func TestBackupReadPastItsStepDeadlineIsNotKept(t *testing.T) {
	for _, read := range []keptRead{readsBeforeStart[1], readsBeforeStart[3]} {
		t.Run(read.step, func(t *testing.T) {
			f := newCrashedBackup(t, true)
			f.engine.adapters = liveFailure{f.replies, read.step, func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			}}
			for {
				current, err := f.durable.GetOperation(resumedBackupID)
				if err != nil {
					t.Fatal(err)
				}
				if index := firstPendingStep(current.Record); current.Record.Steps[index].StepID == read.step {
					break
				}
				if _, err := f.engine.Advance(f.ctx, resumedBackupID); err != nil {
					t.Fatal(err)
				}
			}
			f.engine.stepTimeout = time.Second
			failed := f.run(t)
			f.checkStopped(t, failed, read.step, read.failed(1))
			checkInvocationFailed(t, errorCode(failed.Error))
		})
	}
}
