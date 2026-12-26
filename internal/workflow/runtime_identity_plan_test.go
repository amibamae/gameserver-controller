package workflow

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// oldRuntimeIdentity advertises the capabilities at version 1, as adapters did
// before they had to report runtime_id.
type oldRuntimeIdentity struct {
	adapterRuntime
	capabilities map[string]bool
}

func (o oldRuntimeIdentity) Descriptor(adapterID string) (adapter.Descriptor, error) {
	descriptor, err := o.adapterRuntime.Descriptor(adapterID)
	descriptor.Capabilities = append([]adapter.Capability(nil), descriptor.Capabilities...)
	for i := range descriptor.Capabilities {
		if o.capabilities[descriptor.Capabilities[i].Name] {
			descriptor.Capabilities[i].Version = "1"
		}
	}
	return descriptor, err
}

var runtimeIdentityCapabilities = map[string]bool{"execution.unit.inspect": true, "game.readiness.check": true}

// planVersionOne makes a plan one that was stored before plans had to pin
// version 2.
func planVersionOne(steps []store.OperationStep) {
	for i := range steps {
		if runtimeIdentityCapabilities[steps[i].CapabilityName] {
			steps[i].CapabilityVersion = "1"
		}
	}
}

func newVersionOneProvision(t *testing.T) startingRun {
	t.Helper()
	f := newProvisionPlanFixture(t)
	steps, err := f.workflow.BuildPlan(context.Background(), f.operation)
	if err != nil {
		t.Fatal(err)
	}
	planVersionOne(steps)
	return scriptStartingProvision(t, f, acceptProvisionSteps(t, f, steps))
}

const versionOneBackupID = "backup-version-one"

// newVersionOneBackup finishes one resuming backup and accepts a second one
// with a version 1 plan.
func newVersionOneBackup(t *testing.T) (resumedBackupFixture, startingRun) {
	t.Helper()
	f := newResumedBackupFixture(t, true)
	next := f.run(t)
	if next.Status != protocolstate.OperationSucceeded {
		t.Fatalf("first backup ended %s: %s", next.Status, next.Error)
	}
	f.backupID = versionOneBackupID
	next = store.OperationRecord{OperationID: f.backupID, OperationType: next.OperationType, ProtocolVersion: next.ProtocolVersion, Target: next.Target,
		ActorID: next.ActorID, IdempotencyKey: f.backupID, RequestFingerprint: next.RequestFingerprint, RequestSnapshot: next.RequestSnapshot}
	var err error
	if next.Steps, err = f.definition.BuildPlan(f.ctx, next); err != nil {
		t.Fatal(err)
	}
	planVersionOne(next.Steps)
	if _, _, err := f.durable.AcceptOperation(next, testProof(85), []string{store.LogicalServerLockScope(startTestEnvID, startTestServerID)}); err != nil {
		t.Fatal(err)
	}
	return f, newStartingRun(f.durable, f.engine, f.backupID)
}

// useVersionOneAdapters runs the operation with adapters that were not upgraded.
func (r startingRun) useVersionOneAdapters() {
	r.engine.adapters = oldRuntimeIdentity{adapterRuntime: r.engine.adapters, capabilities: runtimeIdentityCapabilities}
}

// versionOneOutcome is how a stored version 1 plan ended.
type versionOneOutcome struct {
	operation  protocolstate.OperationStatus
	code       string
	server     protocolstate.ServerState
	generation string
}

// checkNeverStarted requires the outcome, the instance to be kept and the unit
// start never to have been dispatched.
func (want versionOneOutcome) checkNeverStarted(t *testing.T, run startingRun, startStep string) store.OperationRecord {
	t.Helper()
	ended, server := run.run(t), run.server(t)
	got := versionOneOutcome{ended.Status, errorCode(ended.Error), server.LifecycleState, server.DataGenerationStatus}
	if got != want {
		t.Fatalf("version 1 plan ended %+v, want %+v: %s", got, want, ended.Error)
	}
	if attempt := operationStep(ended, startStep).Attempt; attempt != 0 || run.replies.starts != 0 {
		t.Errorf("the unit start ran %d attempts and %d calls, want none", attempt, run.replies.starts)
	}
	if len(server.InstanceRef) == 0 {
		t.Error("the server lost its provider instance")
	}
	return ended
}

// TestStoredVersionOnePlanNeverStartsTheUnit pins that a plan stored before
// version 2 was required is refused before its unit start, whatever the
// adapters report by now, and that it does not keep the server locked.
func TestStoredVersionOnePlanNeverStartsTheUnit(t *testing.T) {
	const unmet = "core.safety.precondition_unmet"
	checkMessage := func(t *testing.T, ended store.OperationRecord) {
		t.Helper()
		if message := stepFieldString(ended.Error, "message"); message != startWithoutRuntimeIdentity {
			t.Errorf("message = %q, want %q", message, startWithoutRuntimeIdentity)
		}
	}
	t.Run("provision", func(t *testing.T) {
		run := newVersionOneProvision(t)
		run.useVersionOneAdapters()
		checkMessage(t, versionOneOutcome{protocolstate.OperationFailed, unmet, protocolstate.ServerFailed, "unknown"}.checkNeverStarted(t, run, provisionStartUnitStep))
	})
	// No earlier step of a provision uses the changed capabilities, so it also
	// gets this far with upgraded adapters.
	t.Run("provision with upgraded adapters", func(t *testing.T) {
		run := newVersionOneProvision(t)
		checkMessage(t, versionOneOutcome{protocolstate.OperationFailed, unmet, protocolstate.ServerFailed, "unknown"}.checkNeverStarted(t, run, provisionStartUnitStep))
	})
	t.Run("backup", func(t *testing.T) {
		f, run := newVersionOneBackup(t)
		adapters := run.engine.adapters
		run.useVersionOneAdapters()
		checkMessage(t, versionOneOutcome{protocolstate.OperationFailed, "core.safety.backup_precondition_unmet", protocolstate.ServerStopped, "known"}.checkNeverStarted(t, run, backupStartRuntimeStep))
		run.engine.adapters = adapters
		f.accept(t, followUpBackupID, false, 84)
		if followUp := f.run(t); followUp.Status != protocolstate.OperationSucceeded {
			t.Fatalf("follow-up backup ended %s: %s", followUp.Status, followUp.Error)
		}
	})
	t.Run("restore", func(t *testing.T) {
		run := newEditedStartingRestore(t, planVersionOne)
		run.useVersionOneAdapters()
		checkMessage(t, versionOneOutcome{protocolstate.OperationFailed, unmet, protocolstate.ServerFailed, "known"}.checkNeverStarted(t, run, restoreStartStep))
	})
}

// TestStoredVersionOneInspectionIsHeldByUpgradedAdapters pins that a backup
// or restore is held at its first unit inspection, before it changes anything,
// when the adapters no longer offer the planned version.
func TestStoredVersionOneInspectionIsHeldByUpgradedAdapters(t *testing.T) {
	const unavailable = "core.compatibility.capability_unavailable"
	t.Run("backup", func(t *testing.T) {
		_, run := newVersionOneBackup(t)
		versionOneOutcome{protocolstate.OperationNeedsOperator, unavailable, protocolstate.ServerReady, "known"}.checkNeverStarted(t, run, backupStartRuntimeStep)
	})
	t.Run("restore", func(t *testing.T) {
		run := newEditedStartingRestore(t, planVersionOne)
		versionOneOutcome{protocolstate.OperationNeedsOperator, unavailable, protocolstate.ServerStopped, "unknown"}.checkNeverStarted(t, run, restoreStartStep)
	})
}

// TestVersionOneStartThatRanIsNotReportedAsNeverIssued pins that the refusal is
// definitive only for the unit start, only for its planned versions, and only
// while it was never dispatched.
func TestVersionOneStartThatRanIsNotReportedAsNeverIssued(t *testing.T) {
	type handler interface {
		HandlePreconditionFailure(context.Context, store.OperationRecord, store.OperationStep, error) (Resolution, error)
	}
	for _, tc := range []struct {
		workflow handler
		proof    startedReadiness
		start    string
	}{
		{&ServerProvisionWorkflow{}, provisionReadiness, provisionStartUnitStep},
		{&ServerBackupWorkflow{}, backupReadiness, backupStartRuntimeStep},
		{&ServerRestoreWorkflow{}, restoreReadiness, restoreStartStep},
	} {
		steps := []store.OperationStep{{StepID: tc.proof.inspectStep, CapabilityVersion: "1"}, {StepID: tc.proof.readinessStep, CapabilityVersion: "1"}}
		operation, versionOne := store.OperationRecord{OperationID: "version-one", Steps: steps}, tc.proof.checkCapabilities(steps)
		for _, refused := range []struct {
			step  store.OperationStep
			cause error
			want  ResolutionState
		}{
			{store.OperationStep{StepID: tc.start}, versionOne, ResolutionDefinitiveError},
			{store.OperationStep{StepID: tc.start, Attempt: 1}, versionOne, ResolutionNeedsOperator},
			{store.OperationStep{StepID: tc.start}, errors.New("another reason"), ResolutionNeedsOperator},
			{store.OperationStep{StepID: tc.proof.inspectStep}, versionOne, ResolutionNeedsOperator},
		} {
			got, err := tc.workflow.HandlePreconditionFailure(context.Background(), operation, refused.step, refused.cause)
			if err != nil || got.State != refused.want {
				t.Errorf("%s: %s after %d attempts with %v = %s, %v; want %s", tc.proof.operationType, refused.step.StepID, refused.step.Attempt, refused.cause, got.State, err, refused.want)
			}
		}
	}
}

// planWithVersionOne plans one operation type while the named capability is
// only offered at version 1. started selects a plan that starts the unit.
type planWithVersionOne func(t *testing.T, capabilities map[string]bool, started bool) ([]store.OperationStep, error)

func planProvisionVersionOne(t *testing.T, capabilities map[string]bool, _ bool) ([]store.OperationStep, error) {
	f := newProvisionPlanFixture(t)
	f.workflow.adapters = oldRuntimeIdentity{adapterRuntime: f.workflow.adapters, capabilities: capabilities}
	return f.workflow.BuildPlan(context.Background(), f.operation)
}

func planBackupVersionOne(t *testing.T, capabilities map[string]bool, started bool) ([]store.OperationStep, error) {
	workflow, operation := newBackupPlanFixture(t, started)
	workflow.adapters = oldRuntimeIdentity{adapterRuntime: workflow.adapters, capabilities: capabilities}
	return workflow.BuildPlan(context.Background(), operation)
}

func planRestoreVersionOne(t *testing.T, capabilities map[string]bool, started bool) ([]store.OperationStep, error) {
	parameters := restoreR3Replace
	if started {
		parameters = restoreR3ReplaceStart
	}
	f := newRestoreR3Fixture(t, parameters)
	f.workflow.adapters = oldRuntimeIdentity{adapterRuntime: f.workflow.adapters, capabilities: capabilities}
	return f.workflow.BuildPlan(context.Background(), f.operation)
}

// TestPlanWithAStartRequiresRuntimeIdentity pins that a plan that starts the
// unit is refused before anything changes when the unit inspection or the
// readiness check cannot name the runtime.
func TestPlanWithAStartRequiresRuntimeIdentity(t *testing.T) {
	for _, workflow := range []struct {
		operationType, inspect, readiness string
		plan                              planWithVersionOne
	}{
		{"server.provision", provisionInspectUnitStep, provisionReadinessStep, planProvisionVersionOne},
		{"server.backup", backupVerifyRuntimeStep, backupReadinessStep, planBackupVersionOne},
		{"server.restore", restoreVerifyRuntimeStep, restoreReadinessStep, planRestoreVersionOne},
	} {
		for capability, step := range map[string]string{"execution.unit.inspect": workflow.inspect, "game.readiness.check": workflow.readiness} {
			t.Run(workflow.operationType+"/"+capability, func(t *testing.T) {
				steps, err := workflow.plan(t, map[string]bool{capability: true}, true)
				want := fmt.Sprintf("%s requires %s capability version 2, which reports runtime_id; step %q uses version %q", workflow.operationType, capability, step, "1")
				if provisionErrText(err) != want || steps != nil {
					t.Fatalf("BuildPlan = %d steps, %q; want none and %q", len(steps), provisionErrText(err), want)
				}
			})
		}
	}
}

// TestPlanWithoutAStartAcceptsVersionOne pins that a backup that stays stopped
// and a restore without a start still plan with version 1 inspections.
func TestPlanWithoutAStartAcceptsVersionOne(t *testing.T) {
	for name, plan := range map[string]planWithVersionOne{"server.backup": planBackupVersionOne, "server.restore": planRestoreVersionOne} {
		t.Run(name, func(t *testing.T) {
			steps, err := plan(t, runtimeIdentityCapabilities, false)
			if err != nil {
				t.Fatal(err)
			}
			inspections := 0
			for _, step := range steps {
				if step.CapabilityName == "execution.unit.inspect" && step.CapabilityVersion == "1" {
					inspections++
				}
			}
			if inspections == 0 {
				t.Fatal("the plan has no version 1 unit inspection")
			}
		})
	}
}
