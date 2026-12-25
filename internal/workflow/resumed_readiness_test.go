package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// reportsRuntimeIdentity returns the capability at the version that reports
// runtime_id, which a plan with a unit start requires.
func reportsRuntimeIdentity(capability adapter.Capability) adapter.Capability {
	capability.Version = runtimeIdentityCapabilityVersion
	return capability
}

// readinessTimes are the recorded times of a readiness step and what its
// evidence claims.
type readinessTimes struct {
	attempt               int
	started, completed    *time.Time
	observed, checkResult time.Time
}

// record writes the times into the finished operation's readiness step.
func (r readinessTimes) record(t *testing.T, operation *store.OperationRecord, stepID string) {
	t.Helper()
	for i := range operation.Steps {
		step := &operation.Steps[i]
		if step.StepID != stepID {
			continue
		}
		step.Attempt, step.StartedAt, step.CompletedAt = r.attempt, r.started, r.completed
		output := decodeObject(step.Output)
		output["observed_at"] = r.observed.Format(time.RFC3339Nano)
		for _, check := range output["check_results"].([]any) {
			check.(map[string]any)["observed_at"] = r.checkResult.Format(time.RFC3339Nano)
		}
		step.Output = mustMarshal(t, output)
	}
}

// readyCapacity accepts any readiness time for a slot. The store refuses to
// change the time that the finished provision recorded.
type readyCapacity struct{ ProvisionCapacityStore }

func (c readyCapacity) RecordCapacityReady(serverID, _, _ string, _ time.Time) (store.CapacityReservation, error) {
	return store.CapacityReservation{ServerID: serverID}, nil
}

// finishedRun is a succeeded operation whose stored evidence can be changed
// and judged again by completion and by the success result.
type finishedRun struct {
	workflow   startingWorkflow
	definition Definition
	completion CompletionValidator
	operation  store.OperationRecord
}

func finishStartingRun(t *testing.T, workflow startingWorkflow) finishedRun {
	t.Helper()
	run := workflow.build(t)
	workflow.checkReady(t, run)
	stored, err := run.store.GetOperation(run.id)
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := run.engine.definitions.Lookup(stored.Record.OperationType)
	if !ok {
		t.Fatalf("no definition for %s", stored.Record.OperationType)
	}
	if provision, ok := definition.(*ServerProvisionWorkflow); ok {
		provision.capacity = readyCapacity{provision.capacity}
	}
	completion, ok := definition.(CompletionValidator)
	if !ok {
		t.Fatalf("%s has no completion check", stored.Record.OperationType)
	}
	return finishedRun{workflow: workflow, definition: definition, completion: completion, operation: stored.Record}
}

// check requires completion and the success result to refuse the evidence
// with exactly want, or to accept it when want is empty.
func (f finishedRun) check(t *testing.T, operation store.OperationRecord, want string) {
	t.Helper()
	if got := provisionErrText(f.completion.ValidateCompletion(context.Background(), operation)); got != want {
		t.Errorf("ValidateCompletion = %q, want %q", got, want)
	}
	if _, err := f.definition.BuildSuccessResult(context.Background(), operation); provisionErrText(err) != want {
		t.Errorf("BuildSuccessResult error = %q, want %q", provisionErrText(err), want)
	}
}

// readinessClock is read again for every case, so a slow run cannot age the
// evidence of a later one past its TTL.
type readinessClock struct{ now, past, later, limit, tooEarly time.Time }

func newReadinessClock() readinessClock {
	now := time.Now().UTC()
	limit := now.Add(-readinessClockSkew)
	return readinessClock{now: now, past: now.Add(-10 * time.Minute), later: now.Add(10 * time.Minute), limit: limit, tooEarly: limit.Add(-time.Nanosecond)}
}

// evaluatedNow is a first attempt that was answered at once.
func (c readinessClock) evaluatedNow() readinessTimes {
	return readinessTimes{1, &c.now, &c.now, c.now, c.now}
}

// TestReadinessObservationLimit pins both sides of the 30 second allowance.
// A first attempt is bounded by its dispatch, and a repeated one by the time
// its reply was recorded, however long ago the first attempt was dispatched.
func TestReadinessObservationLimit(t *testing.T) {
	const early = "readiness observation predates its dispatch by more than the 30s clock-skew allowance"
	for _, workflow := range startingWorkflows() {
		finished := finishStartingRun(t, workflow)
		earlyCheck := fmt.Sprintf("readiness check %q observation predates its dispatch by more than the 30s clock-skew allowance", finished.firstCheck())
		for _, tc := range []struct {
			name  string
			times func(readinessClock) readinessTimes
			want  string
		}{
			{"first attempt at the limit", func(c readinessClock) readinessTimes { return readinessTimes{1, &c.now, &c.later, c.limit, c.limit} }, ""},
			{"first attempt past the limit", func(c readinessClock) readinessTimes {
				return readinessTimes{1, &c.now, &c.later, c.tooEarly, c.tooEarly}
			}, early},
			{"first attempt with a check past the limit", func(c readinessClock) readinessTimes { return readinessTimes{1, &c.now, &c.later, c.limit, c.tooEarly} }, earlyCheck},
			{"first attempt without a dispatch time", func(c readinessClock) readinessTimes { return readinessTimes{1, nil, &c.now, c.now, c.now} }, "readiness step has no recorded dispatch time"},
			{"repeated attempt at the limit", func(c readinessClock) readinessTimes { return readinessTimes{2, &c.past, &c.now, c.limit, c.limit} }, ""},
			{"repeated attempt past the limit", func(c readinessClock) readinessTimes {
				return readinessTimes{2, &c.past, &c.now, c.tooEarly, c.tooEarly}
			}, early},
			{"repeated attempt with a check past the limit", func(c readinessClock) readinessTimes { return readinessTimes{2, &c.past, &c.now, c.limit, c.tooEarly} }, earlyCheck},
			{"repeated attempt without a completion time", func(c readinessClock) readinessTimes { return readinessTimes{2, &c.now, nil, c.now, c.now} }, "readiness step has no recorded dispatch time"},
			{"repeated attempt with a zero completion time", func(c readinessClock) readinessTimes { return readinessTimes{2, &c.now, new(time.Time), c.now, c.now} }, "readiness step has no recorded dispatch time"},
		} {
			t.Run(workflow.name+"/"+tc.name, func(t *testing.T) {
				operation := provisionR3Clone(finished.operation)
				tc.times(newReadinessClock()).record(t, &operation, workflow.readiness)
				finished.check(t, operation, tc.want)
			})
		}
	}
}

// firstCheck returns the first check that the readiness evidence reports.
func (f finishedRun) firstCheck() string {
	var output startBoundReadiness
	if json.Unmarshal(operationStep(f.operation, f.workflow.readiness).Output, &output) != nil || len(output.CheckResults) == 0 {
		return ""
	}
	return output.CheckResults[0].CheckID
}

// setRuntimeID changes the reported runtime, and omits it when id is empty.
func setRuntimeID(id string) func(map[string]any) {
	return func(output map[string]any) {
		delete(output, "runtime_id")
		if id != "" {
			output["runtime_id"] = id
		}
	}
}

// TestReadinessRuntimeIsExact pins that readiness must name the runtime that
// the unit inspection reported, and that either side omitting it is refused.
func TestReadinessRuntimeIsExact(t *testing.T) {
	for _, workflow := range startingWorkflows() {
		finished := finishStartingRun(t, workflow)
		for _, tc := range []struct{ name, inspected, observed, want string }{
			{"same runtime", "runtime-9", "runtime-9", ""},
			{"other runtime", "runtime-9", "runtime-1", "readiness observation runtime_id does not match the started runtime"},
			{"readiness without runtime", "runtime-9", "", "readiness observation did not report a runtime_id"},
			{"inspection without runtime", "", "runtime-9", "unit inspection after start did not report a runtime_id"},
			{"neither reports it", "", "", "unit inspection after start did not report a runtime_id"},
		} {
			t.Run(workflow.name+"/"+tc.name, func(t *testing.T) {
				operation := provisionR3Clone(finished.operation)
				newReadinessClock().evaluatedNow().record(t, &operation, workflow.readiness)
				provisionR3Output(workflow.inspect, setRuntimeID(tc.inspected))(t, &operation)
				provisionR3Output(workflow.readiness, setRuntimeID(tc.observed))(t, &operation)
				finished.check(t, operation, tc.want)
			})
		}
	}
}

// TestReadinessItselfIsCheckedBeforeItsStart pins the order of the messages:
// a failed check is reported as such, also when the evidence would not prove
// the start either.
func TestReadinessItselfIsCheckedBeforeItsStart(t *testing.T) {
	for _, workflow := range startingWorkflows() {
		t.Run(workflow.name, func(t *testing.T) {
			finished := finishStartingRun(t, workflow)
			operation := provisionR3Clone(finished.operation)
			clock := newReadinessClock()
			readinessTimes{1, nil, &clock.now, clock.now, clock.now}.record(t, &operation, workflow.readiness)
			provisionR3Output(workflow.readiness, func(output map[string]any) {
				output["runtime_id"] = "other-runtime"
				check := output["check_results"].([]any)[0].(map[string]any)
				check["result"], check["reason_code"] = "fail", "not_ready"
			})(t, &operation)
			finished.check(t, operation, fmt.Sprintf("required readiness check %q did not pass at its declared version", finished.firstCheck()))
		})
	}
}

// TestServerStartKeepsTheFirstDispatchAsBound pins that sharing the check did
// not change server.start: a repeated check is still bounded by the first
// dispatch, not by the time its reply was recorded.
func TestServerStartKeepsTheFirstDispatchAsBound(t *testing.T) {
	f := newStartStopR3Fixture(t)
	operation := startStopR3Ready(t, f)
	startStopR3SetStep(&operation, startReadinessStep, func(step *store.OperationStep) {
		later := step.StartedAt.Add(10 * time.Minute)
		step.Attempt, step.CompletedAt = 2, &later
	})
	if err := f.start.ValidateCompletion(context.Background(), operation); err != nil {
		t.Fatal(err)
	}
}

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

// TestRestoreStartMustBeConfirmedOnTheExactUnit pins that readiness of a
// restored runtime counts only after its start and the inspection after it.
func TestRestoreStartMustBeConfirmedOnTheExactUnit(t *testing.T) {
	const unconfirmed = "server.restore runtime start was not confirmed on the exact unit"
	finished := finishStartingRun(t, startingWorkflows()[2])
	otherUnit := decodeObject(json.RawMessage(startTestUnit))
	otherUnit["external_id"] = "other-unit"
	for name, change := range map[string]func(*testing.T, *store.OperationRecord){
		"start did not succeed": provisionR3Step(restoreStartStep, func(step *store.OperationStep) { step.Status = protocolstate.StepFailed }),
		"inspection missing":    provisionR3Step(restoreVerifyRuntimeStep, func(step *store.OperationStep) { step.Status = protocolstate.StepFailed }),
		"unit stopped":          provisionR3Output(restoreVerifyRuntimeStep, provisionR3Set("state", "stopped")),
		"other unit":            provisionR3Output(restoreVerifyRuntimeStep, provisionR3Set("unit_ref", otherUnit)),
	} {
		t.Run(name, func(t *testing.T) {
			operation := provisionR3Clone(finished.operation)
			change(t, &operation)
			finished.check(t, operation, unconfirmed)
		})
	}
}

// TestCompletedBackupValidationFailsClosed pins the branches that the success
// result cannot reach after completion validated the same step.
func TestCompletedBackupValidationFailsClosed(t *testing.T) {
	for _, tc := range []struct{ name, output, input, want string }{
		{"valid", `{"backup_id":"backup-1"}`, `{"manifest":{"backup_id":"backup-1"}}`, ""},
		{"undecodable output", `[]`, `{"manifest":{}}`, "decode completed backup validation output"},
		{"undecodable input", `{}`, `[]`, "completed backup validation has no resolved manifest"},
		{"no manifest", `{}`, `{}`, "completed backup validation has no resolved manifest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := store.OperationStep{StepID: backupValidateStep, Input: json.RawMessage(tc.input), Output: json.RawMessage(tc.output)}
			validation, manifest, err := completedBackupValidation(store.OperationRecord{Steps: []store.OperationStep{step}})
			if provisionErrText(err) != tc.want {
				t.Fatalf("error = %q, want %q", provisionErrText(err), tc.want)
			}
			if err == nil && (validation.BackupID != "backup-1" || manifest["backup_id"] != "backup-1") {
				t.Errorf("validation %+v with manifest %v, want both for backup-1", validation, manifest)
			}
		})
	}
}
