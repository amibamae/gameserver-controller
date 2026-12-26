package workflow

import (
	"context"
	"encoding/json"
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
