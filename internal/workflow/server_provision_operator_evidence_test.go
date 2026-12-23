package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestWithOperatorResumesNeedsAWorkflowAndSource(t *testing.T) {
	const want = "provision workflow and operator resume source are required"
	if _, err := (*ServerProvisionWorkflow)(nil).WithOperatorResumes(resumeTestDecisions{}); provisionErrText(err) != want {
		t.Fatalf("nil workflow = %v, want %q", err, want)
	}
	if _, err := (&ServerProvisionWorkflow{}).WithOperatorResumes(nil); provisionErrText(err) != want {
		t.Fatalf("nil source = %v, want %q", err, want)
	}
}

// namedExecutionCase reconciles a call that never answered, with the
// execution an operator named for it.
type namedExecutionCase struct {
	name        string
	executionID string
	decision    func(*store.OperatorResumeRecord)
	source      error
	operation   func(*testing.T, *store.OperationRecord)
	step        func(*store.OperationStep)
	inspection  func(map[string]any)
	want        provisionR3Resolution
	noCall      bool
}

func runNamedExecution(t *testing.T, inspected provisionR3Inspected, test namedExecutionCase) {
	t.Helper()
	c := provisionR3Complete(t, inspected.restore)
	fake := c.f.hosting
	if inspected.restore {
		fake = c.f.game
	}
	reply := provisionR3InspectionOf(inspected.stepID, test.inspection)(t, c)
	provisionR3Reply(t, fake, inspected.capability, reply)
	operation, step := test.lostCall(t, c.operation, inspected.stepID)
	configured, err := c.f.workflow.WithOperatorResumes(resumeTestDecisions{decision: test.namedDecision(step), err: test.source})
	if err != nil {
		t.Fatal(err)
	}
	want := test.want
	if want.Output == "SAME" {
		want.Output = string(reply.Output)
	}
	got := sameRef(provisionR3Resolve(configured.Reconcile(context.Background(), operation, step)), want)
	if got != want {
		t.Fatalf("Reconcile = %#v, want %#v", got, want)
	}
	if calls := countNamedInspections(fake, inspected.capability); (calls == 0) != test.noCall {
		t.Fatalf("%s calls = %d, want none: %v", inspected.capability, calls, test.noCall)
	}
}

// lostCall is the operation with its step at stepID left outcome_unknown and
// unanswered, as a lost call leaves it, after the case's own changes.
func (test namedExecutionCase) lostCall(t *testing.T, original store.OperationRecord, stepID string) (store.OperationRecord, store.OperationStep) {
	t.Helper()
	operation := provisionR3Clone(original)
	if test.operation != nil {
		test.operation(t, &operation)
	}
	step := operationStep(operation, stepID)
	step.Status, step.Output, step.ExternalOperationRef = protocolstate.StepOutcomeUnknown, nil, nil
	if test.step != nil {
		test.step(&step)
	}
	return operation, step
}

// namedDecision is the operator's decision for step, after the case's changes.
func (test namedExecutionCase) namedDecision(step store.OperationStep) store.OperatorResumeRecord {
	decision := store.OperatorResumeRecord{StepID: step.StepID, StepAttempt: step.Attempt, ExecutionID: test.executionID}
	if test.decision != nil {
		test.decision(&decision)
	}
	return decision
}

// sameRef writes want's reference into got when both name the same JSON
// value, so a difference only in spacing or key order does not fail.
func sameRef(got, want provisionR3Resolution) provisionR3Resolution {
	if got.Ref != "" && want.Ref != "" && equalJSON(json.RawMessage(got.Ref), json.RawMessage(want.Ref)) {
		got.Ref = want.Ref
	}
	return got
}

func countNamedInspections(fake *fakeadapter.Scripted, capability string) int {
	count := 0
	for _, call := range fake.Calls() {
		if call.Params.Capability == capability {
			count++
		}
	}
	return count
}

// unnamedExecutionCases hold the step without asking the adapter, because no
// usable name was given for this exact call.
func unnamedExecutionCases(executionID string) []namedExecutionCase {
	held := provisionR3Resolution{State: ResolutionNeedsOperator}
	return []namedExecutionCase{
		{name: "no decision", source: store.ErrOperatorResumeNotFound, want: held, noCall: true},
		{name: "unreadable decision", source: errors.New("offline"), executionID: executionID, noCall: true,
			want: provisionR3Resolution{State: ResolutionNeedsOperator, Error: "ERR:read operator resume: offline"}},
		{name: "decision without an execution", want: held, noCall: true},
		{name: "decision for another step", executionID: executionID, want: held, noCall: true,
			decision: func(d *store.OperatorResumeRecord) { d.StepID = provisionCreateStep }},
		{name: "decision for another attempt", executionID: executionID, want: held, noCall: true,
			decision: func(d *store.OperatorResumeRecord) { d.StepAttempt++ }},
	}
}

func TestServerProvisionReconcilesTheNamedBootstrap(t *testing.T) {
	held := provisionR3Resolution{State: ResolutionNeedsOperator}
	unfinished := func(state string) func(map[string]any) {
		return func(m map[string]any) {
			m["state"] = state
			delete(m, "completed_at")
			delete(m, "exit_code")
			delete(m, "validation_evidence")
		}
	}
	cases := append(unnamedExecutionCases("bootstrap-r3"), []namedExecutionCase{
		{name: "confirmed", executionID: "bootstrap-r3", want: provisionR3Resolution{State: ResolutionCompleted, Output: "SAME", Ref: provisionR3BootstrapRef}},
		{name: "still running", executionID: "bootstrap-r3", inspection: unfinished("running"), want: provisionR3Resolution{State: ResolutionPending, Ref: provisionR3BootstrapRef}},
		{name: "confirmed failed", executionID: "bootstrap-r3", inspection: func(m map[string]any) { m["state"] = "failed" },
			want: provisionR3Resolution{State: ResolutionDefinitiveError, Ref: provisionR3BootstrapRef, Error: "core.bootstrap.failed"}},
		{name: "state unknown", executionID: "bootstrap-r3", inspection: unfinished("unknown"), want: held},
		{name: "another execution", executionID: "bootstrap-other", want: held},
		{name: "another VM", executionID: "bootstrap-r3", inspection: provisionR3SetIn("instance_ref", "external_id", "vm-other"), want: held},
		{name: "another revision", executionID: "bootstrap-r3", inspection: provisionR3Set("revision", "bootstrap-2"), want: held},
		{name: "another digest", executionID: "bootstrap-r3", inspection: provisionR3Set("digest", "sha256:"+provisionR3Hex64), want: held},
		{name: "no pinned bootstrap", executionID: "bootstrap-r3", noCall: true, want: held,
			step: func(s *store.OperationStep) { s.Input = json.RawMessage(`{"bootstrap":{"revision":"bootstrap-1"}}`) }},
		{name: "recorded reference kept", executionID: "bootstrap-r3", step: func(s *store.OperationStep) { s.ExternalOperationRef = json.RawMessage(provisionR3BootstrapRef) },
			inspection: unfinished("unknown"), want: provisionR3Resolution{State: ResolutionNeedsOperator, Ref: provisionR3BootstrapRef}},
		{name: "conflicting recorded reference", executionID: "bootstrap-other", noCall: true,
			step: func(s *store.OperationStep) { s.ExternalOperationRef = json.RawMessage(provisionR3BootstrapRef) },
			want: provisionR3Resolution{State: ResolutionNeedsOperator, Ref: provisionR3BootstrapRef}},
	}...)
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			runNamedExecution(t, provisionR3Inspected{stepID: provisionBootstrapStep, capability: "hosting.bootstrap.inspect"}, test)
		})
	}
}

func TestServerProvisionReconcilesTheNamedRestore(t *testing.T) {
	held := provisionR3Resolution{State: ResolutionNeedsOperator}
	cases := append(unnamedExecutionCases("restore-r3"), []namedExecutionCase{
		{name: "confirmed", executionID: "restore-r3", want: provisionR3Resolution{State: ResolutionCompleted, Output: "SAME", Ref: provisionR3RestoreRef}},
		{name: "confirmed rejected", executionID: "restore-r3", inspection: func(m map[string]any) { m["outcome"] = "rejected"; delete(m, "validation_checks") },
			want: provisionR3Resolution{State: ResolutionDefinitiveError, Ref: provisionR3RestoreRef, Error: "core.restore.rejected"}},
		{name: "outcome unknown", executionID: "restore-r3", inspection: func(m map[string]any) { m["outcome"] = "outcome_unknown"; delete(m, "validation_checks") }, want: held},
		{name: "another execution", executionID: "restore-other", want: held},
		{name: "another backup", executionID: "restore-r3", inspection: provisionR3Set("backup_id", "other"), want: held},
		{name: "another generation", executionID: "restore-r3", inspection: provisionR3Set("target_data_generation_id", "gen-other"), want: held},
		{name: "another check", executionID: "restore-r3", inspection: func(m map[string]any) {
			m["validation_checks"].([]any)[0].(map[string]any)["check_id"] = "other.check"
		}, want: held},
	}...)
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			runNamedExecution(t, provisionR3Inspected{restore: true, stepID: provisionRestoreStep, capability: "game.restore.inspect"}, test)
		})
	}
}

// TestNamedExecutionNeverHelpsAnotherStep keeps a name recorded for a step
// that has no execution of its own from changing its reconciliation.
func TestNamedExecutionNeverHelpsAnotherStep(t *testing.T) {
	w := &ServerProvisionWorkflow{resumes: resumeTestDecisions{decision: store.OperatorResumeRecord{StepID: provisionInstallStep, ExecutionID: "x"}}}
	step := store.OperationStep{StepID: provisionInstallStep}
	claimed, ok, err := w.claimNamedExecution(store.OperationRecord{}, step)
	if ok || err != nil || len(claimed.ExternalOperationRef) != 0 {
		t.Fatalf("claimNamedExecution = %+v, %v, %v; want the step unchanged", claimed, ok, err)
	}
}
