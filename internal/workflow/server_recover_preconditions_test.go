package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// recoverEvidenceCase rechecks one step against a mutated copy of a
// completed recovery's stored evidence.
type recoverEvidenceCase struct {
	name    string
	stepID  string
	mutate  func(*store.OperationRecord)
	message string
}

func clearStepOutput(stepID string) func(*store.OperationRecord) {
	return func(operation *store.OperationRecord) {
		for i := range operation.Steps {
			if operation.Steps[i].StepID == stepID {
				operation.Steps[i].Output = nil
			}
		}
	}
}

func editStep(stepID string, edit func(*store.OperationStep)) func(*store.OperationRecord) {
	return func(operation *store.OperationRecord) {
		for i := range operation.Steps {
			if operation.Steps[i].StepID == stepID {
				edit(&operation.Steps[i])
			}
		}
	}
}

func runRecoverEvidenceCases(t *testing.T, f *recoverFixture, completed store.OperationRecord, tests []recoverEvidenceCase) {
	t.Helper()
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			operation := completed
			operation.Steps = append([]store.OperationStep(nil), completed.Steps...)
			if test.mutate != nil {
				test.mutate(&operation)
			}
			step := operationStep(operation, test.stepID)
			step.StepID = test.stepID
			err := f.workflow.CheckPreconditions(context.Background(), operation, step)
			if err == nil || err.Error() != test.message {
				t.Fatalf("precondition error = %v, want %q", err, test.message)
			}
			var refusal *recoverRefusal
			if errors.As(err, &refusal) {
				t.Fatalf("operator-review error %q was classified as a definitive refusal", err)
			}
		})
	}
}

// TestServerRecoverPreconditionsNeedOperatorForUnprovenEvidence rechecks
// each step against evidence that is missing, unbound or out of order.
// None of these is a definitive refusal, so each suspends the operation
// for an operator instead of failing it.
func TestServerRecoverPreconditionsNeedOperatorForUnprovenEvidence(t *testing.T) {
	f := newRecoverFixture(t)
	completed := f.run(t).Record
	runRecoverEvidenceCases(t, f, completed, []recoverEvidenceCase{
		{"unsupported step", "not-a-step", nil, `unsupported server.recover step "not-a-step"`},
		{"save outside draining", recoverSaveStep, nil, "game save requires the draining server"},
		{"second restart attempt", recoverRestartStep, editStep(recoverRestartStep, func(s *store.OperationStep) { s.Attempt = 1 }),
			"server.recover dispatches an in-place restart at most once; an uncertain restart needs an operator"},
		{"restart outside draining", recoverRestartStep, editStep(recoverRestartStep, func(s *store.OperationStep) { s.Attempt = 0 }),
			"restart requires the draining server"},
		{"verify outside stopped", recoverVerifyRuntimeStep, nil, "runtime verification requires the stopped server after a clean restart"},
		{"readiness outside starting", recoverReadinessStep, nil, "game readiness requires the starting server"},
		{"health without instance evidence", recoverHealthStep, clearStepOutput(recoverInspectInstanceStep),
			"game health check requires the exact provider instance to be active"},
		{"drain without health evidence", recoverDrainStep, clearStepOutput(recoverHealthStep),
			"game health observation does not name the exact server, instance and release"},
		{"drain without runtime evidence", recoverDrainStep, clearStepOutput(recoverInspectRuntimeStep),
			"runtime inspection does not show the exact unit, host and release running with a runtime_id"},
	})
	other := completed
	other.OperationType = "server.start"
	if err := f.workflow.CheckPreconditions(context.Background(), other, operationStep(completed, recoverDrainStep)); err == nil ||
		err.Error() != "server.recover operation and context are required" {
		t.Fatalf("foreign operation precondition = %v", err)
	}
}

// TestServerRecoverPreconditionsWhileDraining rechecks the save and restart
// against a draining server whose stored evidence is incomplete or out of
// order.
func TestServerRecoverPreconditionsWhileDraining(t *testing.T) {
	f := newRecoverFixture(t)
	completed := f.run(t).Record
	seedLifecycleTransitions(t, f.store, f.schemas.ProtocolVersion(), "drain-placeholder", protocolstate.ServerDraining)
	earlySave := func(s *store.OperationStep) {
		s.Output = setJSONField(t, s.Output, "saved_at", "2000-01-01T00:00:00Z")
	}
	forced := func(s *store.OperationStep) {
		s.Attempt = 0
		s.ResolvedInput = setJSONField(t, s.ResolvedInput, "force", true)
	}
	firstAttempt := editStep(recoverRestartStep, func(s *store.OperationStep) { s.Attempt = 0 })
	runRecoverEvidenceCases(t, f, completed, []recoverEvidenceCase{
		{"save without drain evidence", recoverSaveStep, clearStepOutput(recoverDrainStep),
			"game save requires the proxy to confirm the exact backend drained and not routable"},
		{"restart without save evidence", recoverRestartStep, func(o *store.OperationRecord) { firstAttempt(o); clearStepOutput(recoverSaveStep)(o) },
			"restart requires a confirmed drain, a running inspected runtime and a confirmed game save of this operation"},
		{"save before the inspection", recoverRestartStep, func(o *store.OperationRecord) { firstAttempt(o); editStep(recoverSaveStep, earlySave)(o) },
			"restart requires the game save to follow the inspection of the runtime it replaces"},
		{"forced restart input", recoverRestartStep, editStep(recoverRestartStep, forced),
			"restart input is not bound to the inspected runtime and this operation's confirmed save"},
	})
}

func setJSONField(t *testing.T, raw json.RawMessage, field string, value any) json.RawMessage {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	decoded[field] = value
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// TestServerRecoverRestartsDegradedServer recovers a degraded server along
// the same drain, save, restart, readiness and registration path.
func TestServerRecoverRestartsDegradedServer(t *testing.T) {
	f := newRecoverFixture(t)
	seedLifecycleTransitions(t, f.store, f.schemas.ProtocolVersion(), "earlier-degrade", protocolstate.ServerDegraded)
	settled := f.run(t)
	if settled.Record.Status != protocolstate.OperationSucceeded || f.server(t).LifecycleState != protocolstate.ServerReady {
		t.Fatalf("status = %s, server = %s, error = %s", settled.Record.Status, f.server(t).LifecycleState, settled.Record.Error)
	}
	f.requireNoHostingMutation(t)
}

// TestServerRecoverReconcileNeverReplaysOtherSteps leaves an uncertain
// drain, save or registration for an operator without any adapter call.
func TestServerRecoverReconcileNeverReplaysOtherSteps(t *testing.T) {
	f := newRecoverFixture(t)
	completed := f.run(t).Record
	before := len(f.log.snapshot())
	for _, stepID := range []string{recoverDrainStep, recoverSaveStep, recoverRegisterStep} {
		resolution, err := f.workflow.Reconcile(context.Background(), completed, operationStep(completed, stepID))
		if err != nil || resolution.State != ResolutionNeedsOperator {
			t.Fatalf("reconcile %s = %#v, %v; want needs_operator", stepID, resolution, err)
		}
	}
	if after := len(f.log.snapshot()); after != before {
		t.Fatalf("reconciliation made %d adapter calls, want 0", after-before)
	}
}
