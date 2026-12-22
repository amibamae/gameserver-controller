package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

const resumeOperator = "alex (uid 0)"

// denyResume refuses every resume, for engines whose tests never resume.
type denyResume struct{}

func (denyResume) AuthorizeResume(context.Context, string, store.OperationRecord) error {
	return errors.New("operator resume is not available in this test")
}

// resumeLog keeps the resume messages a starting controller logs.
type resumeLog []string

func (l *resumeLog) record(message string, fields map[string]any) {
	line := message
	if text, ok := fields["error"].(string); ok {
		line += ": " + text
	}
	*l = append(*l, line)
}

func applyResumes(controller *Runtime) resumeLog {
	log := resumeLog{}
	controller.applyOperatorResumes(context.Background(), log.record)
	return log
}

// decideReferenceHold stops the controller, records the decision in its state
// database as controller-setup does, and returns the refusal, if any.
func (c interruptedReferenceController) decideReferenceHold(t *testing.T, controller *Runtime, decision workflow.OperatorResume) error {
	t.Helper()
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	durable, err := store.OpenBolt(filepath.Join(c.f.dir, "state", "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, refusal := workflow.RecordOperatorResume(durable, decision, time.Now())
	if err := durable.Close(); err != nil {
		t.Fatal(err)
	}
	return refusal
}

func referenceDecision(operationID, stepID, executionID string) workflow.OperatorResume {
	return workflow.OperatorResume{OperationID: operationID, StepID: stepID, Operator: resumeOperator,
		Evidence: "found the execution in the provider's log", ExecutionID: executionID}
}

// resumeLostCall lets the restarted controller hold the lost call, names
// another execution, which keeps the hold, and then names the right one.
func (c interruptedReferenceController) resumeLostCall(t *testing.T, operationID, stepID, executionID string) (*Runtime, store.OperationRecord) {
	t.Helper()
	controller := c.start(t)
	for _, name := range []string{"another-execution", executionID} {
		held := waitReferenceOperationState(t, c.ctx, controller, operationID, protocolstate.OperationNeedsOperator)
		step := referenceStep(t, held, stepID)
		if step.Status != protocolstate.StepOutcomeUnknown || step.Attempt != 1 || len(step.ExternalOperationRef) != 0 {
			t.Fatalf("held %s = %s attempt %d, reference %s", stepID, step.Status, step.Attempt, step.ExternalOperationRef)
		}
		assertReferenceLock(t, controller.Store, operationID)
		if err := c.decideReferenceHold(t, controller, referenceDecision(operationID, stepID, name)); err != nil {
			t.Fatal(err)
		}
		controller = c.start(t)
		c.waitPastHold(t, controller, operationID, held.UpdatedAt)
	}
	return controller, waitReferenceOperation(t, c.ctx, controller, operationID)
}

// waitPastHold waits until the operation has left the hold made at heldAt and
// its reconciliation has settled: held again, or past the resumed step.
func (c interruptedReferenceController) waitPastHold(t *testing.T, controller *Runtime, operationID string, heldAt time.Time) {
	t.Helper()
	for c.ctx.Err() == nil {
		current, err := controller.Store.GetOperation(operationID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Record.UpdatedAt.After(heldAt) && current.Record.Status != protocolstate.OperationReconciling {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the recorded resume was never applied")
}

// TestReferenceControllerResumesALostBootstrapDelivery closes the controller
// while a bootstrap delivery is unanswered. The provision stays held until an
// operator names the execution, then reaches ready with one delivery.
func TestReferenceControllerResumesALostBootstrapDelivery(t *testing.T) {
	f := prepareReferenceFixture(t)
	c := newInterruptedReference(t, f, f.configText(t, false))
	controller := c.start(t)
	runReferenceOperation(t, c.ctx, controller, "server.define", referenceDefinition())
	interrupted := c.interrupt(t, controller, "hosting.bootstrap.deliver",
		referenceRequest{"server.provision", "server.provision", referenceProvisionRequest()})

	controller, provisioned := c.resumeLostCall(t, interrupted.OperationID, "deliver-bootstrap", "bootstrap-reference-1")
	requireOnlyRepeat(t, provisioned, "")
	requireCallsOnce(t, f.dir, "hosting.instance.create", "hosting.bootstrap.deliver",
		"game.install", "execution.unit.create", "execution.unit.start")
	assertReferenceReady(t, controller, provisioned)
}

// TestReferenceControllerResumesALostWakeRestore does the same for a wake
// whose game restore was unanswered: one VM and one restore.
func TestReferenceControllerResumesALostWakeRestore(t *testing.T) {
	c := openColdReference(t)
	interrupted := c.interrupt(t, c.controller, "game.restore", c.wake(c.backup.OperationID))
	var woken store.OperationRecord
	c.controller, woken = c.resumeLostCall(t, interrupted.OperationID, "restore-backup", "restore-reference-1")
	requireOnlyRepeat(t, woken, "")
	c.requireNewCalls(t, map[string]int{"hosting.instance.create": 1, "game.restore": 1, "execution.unit.create": 1, "execution.unit.start": 1})
	c.requireRestoredReady(t, woken)
}

// TestReferenceControllerKeepsALostInstallHeld refuses a decision about a
// call no read can prove. The next start changes nothing.
func TestReferenceControllerKeepsALostInstallHeld(t *testing.T) {
	f := prepareReferenceFixture(t)
	c := newInterruptedReference(t, f, f.configText(t, false))
	controller := c.start(t)
	runReferenceOperation(t, c.ctx, controller, "server.define", referenceDefinition())
	interrupted := c.interrupt(t, controller, "game.install",
		referenceRequest{"server.provision", "server.provision", referenceProvisionRequest()})
	controller = c.start(t)
	held := waitReferenceOperationState(t, c.ctx, controller, interrupted.OperationID, protocolstate.OperationNeedsOperator)

	install := slices.IndexFunc(held.Steps, func(step store.OperationStep) bool { return step.CapabilityName == "game.install" })
	err := c.decideReferenceHold(t, controller, referenceDecision(held.OperationID, held.Steps[install].StepID, ""))
	if err == nil || err.Error() != "game.install: no read-only check can prove what this call did, so the operation stays held" {
		t.Fatalf("decision about a lost install = %v", err)
	}
	controller = c.f.openConfig(t, c.text)
	cleanupReferenceController(t, controller)
	if log := applyResumes(controller); len(log) != 0 {
		t.Fatalf("start logged %v without a decision", log)
	}
	after, err := controller.Store.GetOperation(held.OperationID)
	if err != nil || after.Record.Status != protocolstate.OperationNeedsOperator || !after.Record.UpdatedAt.Equal(held.UpdatedAt) {
		t.Fatalf("operation after a refused decision = %s at %s, %v", after.Record.Status, after.Record.UpdatedAt, err)
	}
	assertReferenceLock(t, controller.Store, held.OperationID)
	requireCallsOnce(t, f.dir, "hosting.instance.create", "hosting.bootstrap.deliver", "game.install")
}

// TestStartRefusesAResumeTheEngineCannotAuthorize stores a decision for a
// held server.define, which the recovery command would refuse. The start logs
// the refusal and leaves the hold, and skips a decision once it is stale.
func TestStartRefusesAResumeTheEngineCannotAuthorize(t *testing.T) {
	f := newFixture(t)
	controller, err := f.build(t, f.load(t, f.configText("execution.local")), f.credentials)
	if err != nil {
		t.Fatal(err)
	}
	cleanupReferenceController(t, controller)
	runtimeR6AcceptDefine(t, controller.Store, controller.Schemas.ProtocolVersion(), runtimeR6DefineParameters)
	held := holdDefineOperation(t, controller)
	if log := applyResumes(controller); len(log) != 0 {
		t.Fatalf("start logged %v without a decision", log)
	}
	if _, err := controller.Store.RecordOperatorResume(store.OperatorResumeRecord{OperationID: held.Record.OperationID, OperationType: "server.define",
		ServerID: held.Record.Target.ServerID, EnvironmentID: held.Record.Target.EnvironmentID, StepID: "define", HoldCode: "core.test.held",
		HeldAt: held.Record.UpdatedAt, Operator: resumeOperator, Evidence: "none", RecordedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	want := resumeLog{"operator resume refused: authorize operation resume: only a server.provision in needs_operator can be resumed"}
	if log := applyResumes(controller); !slices.Equal(log, want) {
		t.Fatalf("start logged %q, want %q", log, want)
	}
	after, err := controller.Store.GetOperation(held.Record.OperationID)
	if err != nil || after.Revision != held.Revision {
		t.Fatalf("a refused resume changed the operation: revision %d, want %d, %v", after.Revision, held.Revision, err)
	}

	next := after.Record
	next.Status, next.Error = protocolstate.OperationReconciling, nil
	if _, err := controller.Store.UpdateOperation(after.Revision, next); err != nil {
		t.Fatal(err)
	}
	if log := applyResumes(controller); len(log) != 0 {
		t.Fatalf("start logged %v for a stale decision", log)
	}
}

func holdDefineOperation(t *testing.T, controller *Runtime) store.StoredOperation {
	t.Helper()
	current, err := controller.Store.GetOperation("define-operation")
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []protocolstate.OperationStatus{protocolstate.OperationRunning, protocolstate.OperationNeedsOperator} {
		next := current.Record
		next.Status = status
		if status == protocolstate.OperationNeedsOperator {
			next.Error = json.RawMessage(`{"code":"core.test.held"}`)
		}
		if current, err = controller.Store.UpdateOperation(current.Revision, next); err != nil {
			t.Fatal(err)
		}
	}
	return current
}

// TestStartReportsUnreadableDecisions damages a stored decision, then closes
// the store. Neither stops the start, and the hold stays.
func TestStartReportsUnreadableDecisions(t *testing.T) {
	f := prepareReferenceFixture(t)
	value := f.load(t, f.configText(t, false))
	controller, err := f.build(t, value, f.credentials)
	if err != nil {
		t.Fatal(err)
	}
	runtimeR6AcceptDefine(t, controller.Store, controller.Schemas.ProtocolVersion(), runtimeR6DefineParameters)
	held := holdDefineOperation(t, controller)
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	damageResumeDecision(t, filepath.Join(f.dir, "state", "controller.db"), held.Record.OperationID)

	if controller, err = f.build(t, value, f.credentials); err != nil {
		t.Fatal(err)
	}
	cleanupReferenceController(t, controller)
	want := resumeLog{"operator resumes not read: corrupt operation store: decode operator resume"}
	if log := applyResumes(controller); !slices.Equal(log, want) {
		t.Fatalf("start logged %q, want %q", log, want)
	}
	if err := controller.Store.Close(); err != nil {
		t.Fatal(err)
	}
	want = resumeLog{"operator resumes not read: database not open"}
	if log := applyResumes(controller); !slices.Equal(log, want) {
		t.Fatalf("start logged %q, want %q", log, want)
	}
}

func damageResumeDecision(t *testing.T, path, operationID string) {
	t.Helper()
	database, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.CreateBucketIfNotExists([]byte("operator_resumes"))
		if err != nil {
			return err
		}
		return bucket.Put([]byte(operationID+"\x0000000000000000000001"), []byte("{"))
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}
