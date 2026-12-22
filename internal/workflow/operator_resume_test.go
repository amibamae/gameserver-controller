package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/simulation"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	resumeTestOperator = "alex (uid 0)"
	resumeTestEvidence = "checked the provider console"
)

var resumeTestTime = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

// resumeTestDecisions answers with one decision, or with err.
type resumeTestDecisions struct {
	decision store.OperatorResumeRecord
	err      error
}

func (d resumeTestDecisions) LatestOperatorResume(string) (store.OperatorResumeRecord, error) {
	return d.decision, d.err
}

// resumeTestHeld is a provision held at stepID with an unknown outcome.
func resumeTestHeld(stepID, capability string) store.OperationRecord {
	return store.OperationRecord{OperationID: "op-1", OperationType: "server.provision", Status: protocolstate.OperationNeedsOperator,
		Target: store.OperationTarget{ServerID: "server-1", EnvironmentID: "staging"}, UpdatedAt: resumeTestTime, CurrentStepID: &stepID,
		Error: json.RawMessage(`{"code":"core.reconciliation.operator_required"}`),
		Steps: []store.OperationStep{{StepID: stepID, CapabilityName: capability, Status: protocolstate.StepOutcomeUnknown, Attempt: 1}}}
}

func resumeTestDecision(operation store.OperationRecord, executionID string) store.OperatorResumeRecord {
	return store.OperatorResumeRecord{OperationID: operation.OperationID, StepID: operation.Steps[0].StepID, StepAttempt: operation.Steps[0].Attempt,
		HeldAt: operation.UpdatedAt, Operator: resumeTestOperator, ExecutionID: executionID}
}

// TestRecordedResumeAuthorizerRefusals pins every refusal with its message.
// The same policy runs when the decision is recorded.
func TestRecordedResumeAuthorizerRefusals(t *testing.T) {
	past := resumeTestTime.Add(-time.Second)
	bootstrapRef := json.RawMessage(provisionR3BootstrapRef)
	tests := []struct {
		name, step, capability, executionID string
		operation                           func(*store.OperationRecord)
		decision                            func(*store.OperatorResumeRecord)
		operator, want                      string
	}{
		{name: "create", step: provisionCreateStep, capability: "hosting.instance.create"},
		{name: "unit start", step: provisionStartUnitStep, capability: "execution.unit.start"},
		{name: "bootstrap with its execution", step: provisionBootstrapStep, capability: "hosting.bootstrap.deliver", executionID: "bootstrap-r3"},
		{name: "bootstrap with its recorded execution", step: provisionBootstrapStep, capability: "hosting.bootstrap.deliver", executionID: "bootstrap-r3",
			operation: func(o *store.OperationRecord) { o.Steps[0].ExternalOperationRef = bootstrapRef }},
		{name: "restore with its execution", step: provisionRestoreStep, capability: "game.restore", executionID: "restore-r3"},
		{name: "install never dispatched", step: provisionInstallStep, capability: "game.install",
			operation: func(o *store.OperationRecord) {
				o.CurrentStepID, o.Steps[0].Status, o.Steps[0].Attempt = nil, protocolstate.StepPending, 0
			}},
		{name: "another operation type", step: provisionCreateStep, operation: func(o *store.OperationRecord) { o.OperationType = "server.restore" },
			want: "only a server.provision in needs_operator can be resumed"},
		{name: "not held", step: provisionCreateStep, operation: func(o *store.OperationRecord) { o.Status = protocolstate.OperationReconciling },
			want: "only a server.provision in needs_operator can be resumed"},
		{name: "deadline passed", step: provisionCreateStep, operation: func(o *store.OperationRecord) { o.Deadline = &past },
			want: "the operation's deadline has passed, so resuming it would fail it and release its server lock"},
		{name: "no unfinished step", step: provisionCreateStep, operation: func(o *store.OperationRecord) { o.Steps[0].Status = protocolstate.StepSucceeded },
			want: "the operation has no unfinished step to resume"},
		{name: "install", step: provisionInstallStep, capability: "game.install",
			want: "game.install: no read-only check can prove what this call did, so the operation stays held"},
		{name: "unit create", step: provisionCreateUnitStep, capability: "execution.unit.create",
			want: "execution.unit.create: no read-only check can prove what this call did, so the operation stays held"},
		{name: "bootstrap without an execution", step: provisionBootstrapStep, capability: "hosting.bootstrap.deliver",
			want: "hosting.bootstrap.deliver: this hold needs the execution ID of the interrupted call"},
		{name: "restore without an execution", step: provisionRestoreStep, capability: "game.restore",
			want: "game.restore: this hold needs the execution ID of the interrupted call"},
		{name: "bootstrap with another execution", step: provisionBootstrapStep, capability: "hosting.bootstrap.deliver", executionID: "other",
			operation: func(o *store.OperationRecord) { o.Steps[0].ExternalOperationRef = bootstrapRef },
			want:      "the execution ID conflicts with the reference recorded for this call"},
		{name: "create with an execution", step: provisionCreateStep, executionID: "vm-1",
			want: "an execution ID is accepted only for an interrupted bootstrap delivery or restore"},
		{name: "decision for an earlier hold", step: provisionCreateStep, decision: func(d *store.OperatorResumeRecord) { d.HeldAt = past },
			want: "no operator resume is recorded for this exact hold"},
		{name: "decision for another step", step: provisionCreateStep, decision: func(d *store.OperatorResumeRecord) { d.StepID = provisionWaitStep },
			want: "no operator resume is recorded for this exact hold"},
		{name: "decision for another attempt", step: provisionCreateStep, decision: func(d *store.OperatorResumeRecord) { d.StepAttempt = 2 },
			want: "no operator resume is recorded for this exact hold"},
		{name: "another operator", step: provisionCreateStep, operator: "sam (uid 0)", want: "the recorded resume names another operator"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			operation := resumeTestHeld(test.step, test.capability)
			if test.operation != nil {
				test.operation(&operation)
			}
			decision := resumeTestDecision(operation, test.executionID)
			if test.decision != nil {
				test.decision(&decision)
			}
			operator := resumeTestOperator
			if test.operator != "" {
				operator = test.operator
			}
			authorizer := &RecordedResumeAuthorizer{decisions: resumeTestDecisions{decision: decision}, now: func() time.Time { return resumeTestTime }}
			if got := provisionErrText(authorizer.AuthorizeResume(context.Background(), operator, operation)); got != test.want {
				t.Fatalf("AuthorizeResume = %q, want %q", got, test.want)
			}
		})
	}
}

func TestRecordedResumeAuthorizerSourceFailures(t *testing.T) {
	operation := resumeTestHeld(provisionCreateStep, "hosting.instance.create")
	unsourced := NewRecordedResumeAuthorizer(nil)
	if err := unsourced.AuthorizeResume(context.Background(), resumeTestOperator, operation); provisionErrText(err) != "operator resume source is required" {
		t.Fatalf("AuthorizeResume without a source = %v", err)
	}
	broken := errors.New("store offline")
	for want, source := range map[string]error{
		"no operator resume is recorded for this exact hold": store.ErrOperatorResumeNotFound,
		"store offline": broken,
	} {
		authorizer := NewRecordedResumeAuthorizer(resumeTestDecisions{err: source})
		if got := provisionErrText(authorizer.AuthorizeResume(context.Background(), resumeTestOperator, operation)); got != want {
			t.Fatalf("AuthorizeResume = %q, want %q", got, want)
		}
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	authorizer := &RecordedResumeAuthorizer{decisions: resumeTestDecisions{}, now: time.Now}
	if err := authorizer.AuthorizeResume(cancelled, resumeTestOperator, operation); !errors.Is(err, context.Canceled) {
		t.Fatalf("AuthorizeResume after cancellation = %v", err)
	}
}

func TestHoldCodeNamesTheSuspension(t *testing.T) {
	for want, raw := range map[string]string{"core.operation.retry_limit": `{"code":"core.operation.retry_limit"}`, "unknown": `{}`} {
		if got := holdCode(store.OperationRecord{Error: json.RawMessage(raw)}); got != want {
			t.Fatalf("holdCode(%s) = %q, want %q", raw, got, want)
		}
	}
	if got := holdCode(store.OperationRecord{}); got != "unknown" {
		t.Fatalf("holdCode without an error = %q, want unknown", got)
	}
}

// resumableProvisionEngine is provisionEngine with the production authorizer
// and operator evidence, as a restarted controller builds them.
func resumableProvisionEngine(t *testing.T, f provisionPlanFixture) *Engine {
	t.Helper()
	workflow, err := NewServerProvisionWorkflow(f.store, f.store, f.registry, f.schemas, &staticProvisionProfileResolver{profile: f.profile}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if workflow, err = workflow.WithOperatorResumes(f.store); err != nil {
		t.Fatal(err)
	}
	authorizer := NewRecordedResumeAuthorizer(f.store)
	definitions := NewDefinitions()
	if err := definitions.Register("server.provision", workflow); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(f.store, f.registry, f.schemas, definitions, authorizer, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

func resumeTestScript(t *testing.T, f provisionPlanFixture, scripts map[string][]fakeadapter.Reply) {
	t.Helper()
	for capability, replies := range scripts {
		if err := f.hosting.SetScript(capability, replies...); err != nil {
			t.Fatal(err)
		}
	}
}

// advanceToHold advances the operation until it needs an operator.
func advanceToHold(t *testing.T, engine *Engine, operationID string) store.StoredOperation {
	t.Helper()
	for range 12 {
		stored, err := engine.Advance(context.Background(), operationID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Record.Status == protocolstate.OperationNeedsOperator {
			return stored
		}
	}
	t.Fatal("the operation was never held")
	return store.StoredOperation{}
}

func recordTestResume(t *testing.T, f provisionPlanFixture, stepID, executionID string) store.OperatorResumeRecord {
	t.Helper()
	record, err := RecordOperatorResume(f.store, OperatorResume{OperationID: f.operation.OperationID, StepID: stepID,
		Operator: resumeTestOperator, Evidence: resumeTestEvidence, ExecutionID: executionID}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return record
}

// requireTestLock checks that the operation still owns its server lock.
func requireTestLock(t *testing.T, f provisionPlanFixture) {
	t.Helper()
	lock, err := f.store.GetResourceLock(store.LogicalServerLockScope(provisionTestEnv, provisionTestServer))
	if err != nil || lock.OperationID != f.operation.OperationID {
		t.Fatalf("server lock = %+v, %v; want it held by %s", lock, err, f.operation.OperationID)
	}
}

// TestOperatorResumeOfALostCreate holds a create whose answer and first
// lookup were lost. Each decision allows one more lookup: no match, an
// incomplete inventory or two matches hold the operation again with its lock
// and slot, and only one exact match completes the step. Every decision is
// applied by a process that reopened the store. No second create is sent,
// although one is scripted.
func TestOperatorResumeOfALostCreate(t *testing.T) {
	f := newProvisionPlanFixture(t)
	acceptProvisionForFaults(t, f)
	lookups := []fakeadapter.Reply{{Err: simulation.ErrTimeout}, provisionLookupReply(t, f, true), provisionLookupReply(t, f, false, provisionLostVM),
		provisionLookupReply(t, f, true, provisionLostVM, provisionR3InstanceRef), provisionLookupReply(t, f, true, provisionLostVM)}
	resumeTestScript(t, f, map[string][]fakeadapter.Reply{
		"hosting.instance.create":               {{Err: simulation.ErrTimeout}, {Err: simulation.ErrTimeout}},
		"hosting.instance.find_by_resource_key": lookups,
	})
	engine := resumableProvisionEngine(t, f)
	held := advanceToHold(t, engine, f.operation.OperationID)

	want := provisionFaultState{Operation: protocolstate.OperationNeedsOperator, Step: protocolstate.StepOutcomeUnknown,
		ErrorCode: "core.reconciliation.operator_required", Creates: 1, Lookups: 1, Capacity: store.CapacityCreateOutcomeUnknown}
	for ; want.Lookups < len(lookups); want.Lookups++ {
		if got := provisionFaultSnapshot(t, f, held); got != want {
			t.Fatalf("hold %d:\n  got  %+v\n  want %+v", want.Lookups, got, want)
		}
		requireTestLock(t, f)
		if _, err := engine.Resume(context.Background(), resumeTestOperator, f.operation.OperationID); provisionErrText(err) != "authorize operation resume: no operator resume is recorded for this exact hold" {
			t.Fatalf("resume of hold %d without its own decision = %v", want.Lookups, err)
		}
		recordTestResume(t, f, provisionCreateStep, "")

		f.store = reopenBolt(t, f)
		engine = resumableProvisionEngine(t, f)
		if _, err := engine.Resume(context.Background(), resumeTestOperator, f.operation.OperationID); err != nil {
			t.Fatal(err)
		}
		if _, err := engine.Resume(context.Background(), resumeTestOperator, f.operation.OperationID); !errors.Is(err, ErrNotRecoverable) {
			t.Fatalf("second resume = %v, want %v", err, ErrNotRecoverable)
		}
		var err error
		if held, err = engine.Advance(context.Background(), f.operation.OperationID); err != nil {
			t.Fatal(err)
		}
	}
	found := provisionFaultState{Operation: protocolstate.OperationRunning, Step: protocolstate.StepSucceeded, Creates: 1, Lookups: len(lookups),
		Capacity: store.CapacityCreateOutcomeUnknown, InstanceRef: provisionLostVM}
	if got := provisionFaultSnapshot(t, f, held); got != found {
		t.Fatalf("after one exact match:\n  got  %+v\n  want %+v", got, found)
	}
	requireTestLock(t, f)
	decisions, err := f.store.ListOperatorResumes(f.operation.OperationID)
	if err != nil || len(decisions) != len(lookups)-1 {
		t.Fatalf("kept %d decisions, %v; want %d", len(decisions), err, len(lookups)-1)
	}
}

// heldBootstrap is a provision whose VM exists and whose bootstrap delivery
// was sent once without an answer.
func heldBootstrap(t *testing.T, inspections ...fakeadapter.Reply) (provisionPlanFixture, *Engine) {
	t.Helper()
	f := newProvisionPlanFixture(t)
	acceptProvisionForFaults(t, f)
	now := time.Now().UTC()
	completed := func(output map[string]any) fakeadapter.Reply {
		output["instance_ref"], output["observed_at"] = json.RawMessage(provisionR3InstanceRef), now.Format(time.RFC3339Nano)
		return fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: mustMarshal(t, output), ObservedAt: now}
	}
	lost := fakeadapter.Reply{Err: simulation.ErrTimeout}
	scripts := map[string][]fakeadapter.Reply{
		"hosting.instance.create":   {completed(map[string]any{"state": "creating"})},
		"hosting.instance.wait":     {completed(map[string]any{"operation_status": "succeeded", "instance_state": "active"})},
		"hosting.bootstrap.deliver": {lost, lost},
	}
	if len(inspections) > 0 {
		scripts["hosting.bootstrap.inspect"] = inspections
	}
	resumeTestScript(t, f, scripts)
	engine := resumableProvisionEngine(t, f)
	held := advanceToHold(t, engine, f.operation.OperationID)
	if step, ok := HeldStep(held.Record); !ok || step.StepID != provisionBootstrapStep {
		t.Fatalf("held at %q, want %q (error %s)", step.StepID, provisionBootstrapStep, held.Record.Error)
	}
	return f, engine
}

// TestOperatorResumeOfALostBootstrap names the wrong execution, then the
// right one. The unconfirmed name is not recorded on the step, so it cannot
// block the correct one, and the delivery is never sent again.
func TestOperatorResumeOfALostBootstrap(t *testing.T) {
	c := provisionR3Complete(t, false)
	inspection := provisionR3InspectionOf(provisionBootstrapStep, nil)(t, c)
	inspection.ObservedAt = time.Now().UTC()
	f, engine := heldBootstrap(t, inspection, inspection)

	if _, err := RecordOperatorResume(f.store, OperatorResume{OperationID: f.operation.OperationID, StepID: provisionBootstrapStep,
		Operator: resumeTestOperator, Evidence: resumeTestEvidence}, time.Now()); !errors.Is(err, ErrResumeNeedsID) {
		t.Fatalf("resume without an execution ID = %v, want %v", err, ErrResumeNeedsID)
	}
	for _, attempt := range []namedBootstrapAttempt{
		{"bootstrap-other", protocolstate.OperationNeedsOperator, protocolstate.StepOutcomeUnknown, ""},
		{"bootstrap-r3", protocolstate.OperationRunning, protocolstate.StepSucceeded, provisionR3BootstrapRef},
	} {
		resumeNamedBootstrap(t, f, engine, attempt)
	}
	if delivered := provisionCallCount(f, "hosting.bootstrap.deliver"); delivered != 1 {
		t.Fatalf("bootstrap deliveries = %d, want 1", delivered)
	}
}

// namedBootstrapAttempt is one operator decision for a held bootstrap and
// what the operation, the step and its recorded reference must then be.
type namedBootstrapAttempt struct {
	executionID string
	status      protocolstate.OperationStatus
	step        protocolstate.StepStatus
	ref         string
}

// resumeNamedBootstrap records the decision, applies it and advances once.
func resumeNamedBootstrap(t *testing.T, f provisionPlanFixture, engine *Engine, attempt namedBootstrapAttempt) {
	t.Helper()
	recordTestResume(t, f, provisionBootstrapStep, attempt.executionID)
	if _, err := engine.Resume(context.Background(), resumeTestOperator, f.operation.OperationID); err != nil {
		t.Fatal(err)
	}
	advanced, err := engine.Advance(context.Background(), f.operation.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	step := operationStep(advanced.Record, provisionBootstrapStep)
	if advanced.Record.Status != attempt.status || step.Status != attempt.step || step.Attempt != 1 {
		t.Fatalf("%s: operation %s, step %s attempt %d; want %s, %s attempt 1", attempt.executionID, advanced.Record.Status, step.Status, step.Attempt, attempt.status, attempt.step)
	}
	if !recordedRef(step, attempt.ref) {
		t.Fatalf("%s: recorded reference = %s, want %q", attempt.executionID, step.ExternalOperationRef, attempt.ref)
	}
	requireTestLock(t, f)
}

// recordedRef reports whether the step records exactly want, or nothing when
// want is empty.
func recordedRef(step store.OperationStep, want string) bool {
	if want == "" {
		return len(step.ExternalOperationRef) == 0
	}
	return equalJSON(step.ExternalOperationRef, json.RawMessage(want))
}

func TestRecordOperatorResumeRefusesWhatTheOperatorDidNotSee(t *testing.T) {
	f, _ := heldBootstrap(t)
	decide := func(change func(*OperatorResume)) error {
		decision := OperatorResume{OperationID: f.operation.OperationID, StepID: provisionBootstrapStep, Operator: resumeTestOperator,
			Evidence: resumeTestEvidence, ExecutionID: "bootstrap-r3"}
		change(&decision)
		_, err := RecordOperatorResume(f.store, decision, time.Now())
		return err
	}
	if err := decide(func(d *OperatorResume) { d.OperationID = "missing" }); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown operation = %v, want %v", err, store.ErrNotFound)
	}
	if got := provisionErrText(decide(func(d *OperatorResume) { d.StepID = provisionCreateStep })); got != `the operation is held at step "deliver-bootstrap", not "create-instance"` {
		t.Fatalf("another step = %q", got)
	}
	if err := decide(func(d *OperatorResume) { d.OperationID = "provision-test-define" }); !errors.Is(err, ErrResumeNotHeld) {
		t.Fatalf("finished define = %v, want %v", err, ErrResumeNotHeld)
	}
	if _, err := f.store.LatestOperatorResume(f.operation.OperationID); !errors.Is(err, store.ErrOperatorResumeNotFound) {
		t.Fatalf("a refused decision was stored: %v", err)
	}
}
