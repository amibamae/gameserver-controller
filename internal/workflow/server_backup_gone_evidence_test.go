package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// These tests restart a controller whose staged backup evidence is gone, or
// only cannot be used now.

func (f *crashedBackup) broker() *FileServerBackupTransferBroker {
	return f.definition.transfers.(*FileServerBackupTransferBroker)
}

// evidenceLosses are the ways in which staged evidence stops existing.
var evidenceLosses = map[string]func(*testing.T, *crashedBackup){
	"expired": func(_ *testing.T, f *crashedBackup) { f.broker().artifactLifetime = time.Nanosecond },
	"removed": func(t *testing.T, f *crashedBackup) { removeStaged(t, f.broker().operationDirectory(resumedBackupID)) },
}

// advanceTo runs every step before next, so the controller stops between two
// steps.
func (f *crashedBackup) advanceTo(t *testing.T, next string) {
	t.Helper()
	for {
		current, err := f.durable.GetOperation(resumedBackupID)
		if err != nil {
			t.Fatal(err)
		}
		index := backupStepIndex(current.Record, next)
		if current.Record.Steps[index-1].Status == protocolstate.StepSucceeded {
			return
		}
		if _, err := f.engine.Advance(f.ctx, resumedBackupID); err != nil {
			t.Fatal(err)
		}
	}
}

// checkEvidenceGone requires the backup to have failed for its lost evidence
// without being usable, and its server to be free, down and unchanged.
func (f *crashedBackup) checkEvidenceGone(t *testing.T, failed store.OperationRecord, step string, want stoppedState) {
	t.Helper()
	f.checkStopped(t, failed, step, want)
	wantError := protocolError("core.safety.backup_precondition_unmet", "safety_blocked",
		"The staged evidence of this backup no longer exists, so the backup cannot be verified and must not be used.",
		resumedBackupID, false, "inspect_operation", false)
	if !equalJSON(failed.Error, wantError) {
		t.Errorf("error = %s, want %s", failed.Error, wantError)
	}
	if data := stepField(failed.Result, "operation_data"); len(data) != 0 {
		t.Errorf("the failed backup reports %s", data)
	}
	checkRefusalResult(t, failed, want.step == protocolstate.StepFailed)
	if server := f.server(t); server.DataGenerationID != backupEngineGeneration {
		t.Errorf("data generation = %s, want it unchanged", server.DataGenerationID)
	}
	if err := f.planDestroy(t, resumedBackupID); err == nil || err.Error() != incompleteBackupError {
		t.Errorf("destroy plan with the failed backup = %v, want %s", err, incompleteBackupError)
	}
}

// checkRefusalResult requires the failure result to list the refused step if
// it had run, and otherwise to say that the backup's conditions are unmet.
func checkRefusalResult(t *testing.T, failed store.OperationRecord, ran bool) {
	t.Helper()
	result := decodeObject(failed.Result)
	steps, conditions := len(asAnySlice(result["failed_steps"])), len(asAnySlice(result["unresolved_conditions"]))
	if ran && (steps != 1 || conditions != 0) || !ran && (steps != 0 || conditions != 1) {
		t.Errorf("the result lists %d failed steps and %d unresolved conditions, step ran = %t", steps, conditions, ran)
	}
}

// checkFollowUp requires a new backup of the server to succeed.
func (f *crashedBackup) checkFollowUp(t *testing.T) {
	t.Helper()
	f.broker().artifactLifetime = time.Hour
	f.accept(t, followUpBackupID, false, 84)
	if next := f.run(t); next.Status != protocolstate.OperationSucceeded {
		t.Fatalf("next backup = %s: %s", next.Status, next.Error)
	}
	if err := f.planDestroy(t, followUpBackupID); err != nil {
		t.Errorf("destroy plan with the next backup = %v, want it accepted", err)
	}
}

// evidenceReads are the reads that need staged evidence of an earlier step.
var evidenceReads = []string{backupDataStepID("readback", "world"), backupValidateStep}

// TestInterruptedBackupReadFailsWhenItsEvidenceIsGone pins that a read whose
// evidence is gone ends the backup, however the controller went down. The
// read cannot change anything, so nothing is left unproven.
func TestInterruptedBackupReadFailsWhenItsEvidenceIsGone(t *testing.T) {
	refused := stoppedState{protocolstate.OperationFailed, protocolstate.StepFailed, 1, protocolstate.ServerStopped, "known", ""}
	for how, interrupt := range map[string]func(*testing.T, *crashedBackup, string){
		"stop":  func(t *testing.T, f *crashedBackup, step string) { f.stopped(t, step, stopBeforeCall) },
		"crash": func(t *testing.T, f *crashedBackup, step string) { f.crash(t, step, false) },
	} {
		for _, step := range evidenceReads {
			for name, lose := range evidenceLosses {
				t.Run(how+"/"+step+"/"+name, func(t *testing.T) {
					f := newCrashedBackup(t, true)
					interrupt(t, f, step)
					f.restart(t)
					lose(t, f)
					before := len(f.calls)
					f.checkEvidenceGone(t, f.run(t), step, refused)
					if after := f.calls[before:]; len(after) != 0 {
						t.Errorf("the refused backup called %v", after)
					}
					f.checkFollowUp(t)
				})
			}
		}
	}
}

// TestUnclaimedBackupStepFailsWhenItsEvidenceIsGone pins the same for a
// controller that stopped between two steps. The upload and the unit start
// were then never sent.
func TestUnclaimedBackupStepFailsWhenItsEvidenceIsGone(t *testing.T) {
	refused := stoppedState{protocolstate.OperationFailed, protocolstate.StepPending, 0, protocolstate.ServerStopped, "known", ""}
	for _, step := range append([]string{backupDataStepID("upload", "world"), backupStartRuntimeStep}, evidenceReads...) {
		for name, lose := range evidenceLosses {
			t.Run(step+"/"+name, func(t *testing.T) {
				f := newCrashedBackup(t, true)
				f.advanceTo(t, step)
				f.restart(t)
				lose(t, f)
				f.checkEvidenceGone(t, f.run(t), step, refused)
				if starts := f.sent("execution.unit.start"); starts != 0 {
					t.Errorf("the refused backup started the unit %d times", starts)
				}
				f.checkFollowUp(t)
			})
		}
	}
}

// unavailableTransfers cannot answer for any staged stream.
type unavailableTransfers struct{ ServerBackupTransferBroker }

func (unavailableTransfers) VerifyStepStreams(context.Context, store.OperationRecord, store.OperationStep, []ServerBackupStreamExpectation) error {
	return errors.New("staging is unavailable")
}

// TestBackupHoldsForEvidenceThatIsNotProvenGone pins that evidence which only
// cannot be used now still waits for an operator with the server held.
func TestBackupHoldsForEvidenceThatIsNotProvenGone(t *testing.T) {
	sources := map[string]string{evidenceReads[0]: backupDataStepID("upload", "world"), evidenceReads[1]: evidenceReads[0]}
	held := stoppedState{protocolstate.OperationNeedsOperator, protocolstate.StepOutcomeUnknown, 1, protocolstate.ServerBackingUp, "known", resumedBackupID}
	for step, source := range sources {
		for name, damage := range map[string]func(*testing.T, *crashedBackup, string){
			"record damaged": func(t *testing.T, _ *crashedBackup, path string) { brokerR3Write(t, path, []byte("{")) },
			"root missing":   func(t *testing.T, f *crashedBackup, _ string) { removeStaged(t, f.broker().root) },
			"broker unavailable": func(_ *testing.T, f *crashedBackup, _ string) {
				f.definition.transfers = unavailableTransfers{f.definition.transfers}
			},
		} {
			t.Run(step+"/"+name, func(t *testing.T) {
				f := newCrashedBackup(t, true)
				f.stopped(t, step, stopBeforeCall)
				f.restart(t)
				_, path, err := f.broker().streamPaths(resumedBackupID, source, 1, "world")
				if err != nil {
					t.Fatal(err)
				}
				damage(t, f, path)
				left := f.run(t)
				f.checkStopped(t, left, step, held)
				if code := errorCode(left.Error); code != "core.safety.precondition_unmet" {
					t.Errorf("hold code = %s", code)
				}
			})
		}
	}
}

// stoppingVerify ends the run when a step's evidence is checked.
type stoppingVerify struct {
	ServerBackupTransferBroker
	stop func()
}

func (s stoppingVerify) VerifyStepStreams(ctx context.Context, operation store.OperationRecord, step store.OperationStep, expectations []ServerBackupStreamExpectation) error {
	err := s.ServerBackupTransferBroker.VerifyStepStreams(ctx, operation, step, expectations)
	s.stop()
	return err
}

// TestBackupStoppedWhileItsEvidenceIsCheckedRefusesNothing pins that the end
// of the run comes first, even when the evidence was just found gone. The
// next run decides.
func TestBackupStoppedWhileItsEvidenceIsCheckedRefusesNothing(t *testing.T) {
	step := evidenceReads[0]
	f := newCrashedBackup(t, true)
	f.advanceTo(t, step)
	f.restart(t)
	evidenceLosses["expired"](t, f)
	broker := f.definition.transfers
	ctx, stop := context.WithCancel(f.ctx)
	defer stop()
	f.definition.transfers = stoppingVerify{broker, stop}
	left, err := f.engine.Run(ctx, resumedBackupID)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("run error = %v, want the cancellation", err)
	}
	f.checkStopped(t, left.Record, step, stoppedState{protocolstate.OperationRunning, protocolstate.StepPending, 0, protocolstate.ServerBackingUp, "known", resumedBackupID})
	f.definition.transfers = broker
	f.checkEvidenceGone(t, f.run(t), step, stoppedState{protocolstate.OperationFailed, protocolstate.StepPending, 0, protocolstate.ServerStopped, "known", ""})
}

// TestLostBackupEvidenceIsDefinitiveOnlyWithoutAnUnprovenCall pins the rule
// itself: a read or a step that was never sent. A call that was sent before
// is held, the unit start included, although it was proven not taken.
func TestLostBackupEvidenceIsDefinitiveOnlyWithoutAnUnprovenCall(t *testing.T) {
	gone := fmt.Errorf("controller-side stream verification failed: %w", stagedEvidenceGoneError{brokerR3ErrNoEvidence})
	f := newBackupR3Fixture(t, true)
	upload := backupDataStepID("upload", "world")
	for _, tc := range []struct {
		step    string
		attempt int
		cause   error
		want    ResolutionState
	}{
		{evidenceReads[0], 0, gone, ResolutionDefinitiveError},
		{evidenceReads[0], 1, gone, ResolutionDefinitiveError},
		{evidenceReads[1], 2, gone, ResolutionDefinitiveError},
		{upload, 0, gone, ResolutionDefinitiveError},
		{upload, 1, gone, ResolutionNeedsOperator},
		{backupStartRuntimeStep, 0, gone, ResolutionDefinitiveError},
		{backupStartRuntimeStep, 1, gone, ResolutionNeedsOperator},
		{evidenceReads[0], 1, errors.New(brokerR3ErrNoEvidence), ResolutionNeedsOperator},
		{evidenceReads[0], 1, os.ErrNotExist, ResolutionNeedsOperator},
	} {
		operation := backupR3Copy(f.complete)
		step := operationStep(operation, tc.step)
		step.Attempt = tc.attempt
		got, err := f.workflow.HandlePreconditionFailure(t.Context(), operation, step, tc.cause)
		if err != nil || got.State != tc.want {
			t.Errorf("%s after %d attempts with %v = %s, %v; want %s", tc.step, tc.attempt, tc.cause, got.State, err, tc.want)
		}
	}
}
