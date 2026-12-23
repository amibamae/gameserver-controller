package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// WithOperatorResumes returns a workflow that can reconcile an interrupted
// bootstrap delivery or restore from the execution an operator named. Without
// it such a step always stays with the operator.
func (w *ServerProvisionWorkflow) WithOperatorResumes(decisions OperatorResumeSource) (*ServerProvisionWorkflow, error) {
	if w == nil || decisions == nil {
		return nil, errors.New("provision workflow and operator resume source are required")
	}
	configured := *w
	configured.resumes = decisions
	return &configured, nil
}

// provisionReconciler settles one interrupted step from read-only evidence.
type provisionReconciler func(context.Context, store.OperationRecord, store.OperationStep) (Resolution, error)

// reconcileNamedExecution runs reconcile with the execution an operator named
// for this exact interrupted call, or unchanged when none was named. The
// name is only a claim: reconcile accepts it when the adapter's inspection of
// that execution matches the recorded target and input. A claim that was not
// confirmed is dropped, so it is never recorded on the step and the operator
// can name another execution. A decision that cannot be read confirms nothing:
// the error holds the step as core.reconciliation.unavailable.
func (w *ServerProvisionWorkflow) reconcileNamedExecution(ctx context.Context, operation store.OperationRecord, step store.OperationStep, reconcile provisionReconciler) (Resolution, error) {
	claimed, ok, err := w.claimNamedExecution(operation, step)
	if err != nil {
		return Resolution{State: ResolutionNeedsOperator, ExternalOperationRef: step.ExternalOperationRef}, err
	}
	if !ok {
		return reconcile(ctx, operation, step)
	}
	resolution, err := reconcile(ctx, operation, claimed)
	if resolution.State == ResolutionNeedsOperator {
		resolution.ExternalOperationRef = step.ExternalOperationRef
	}
	return resolution, err
}

// claimNamedExecution returns a copy of step that carries the named execution
// where its reconciliation looks for one. The copy is never persisted.
func (w *ServerProvisionWorkflow) claimNamedExecution(operation store.OperationRecord, step store.OperationStep) (claimed store.OperationStep, named bool, err error) {
	if w.resumes == nil {
		return step, false, nil
	}
	decision, err := w.resumes.LatestOperatorResume(operation.OperationID)
	if errors.Is(err, store.ErrOperatorResumeNotFound) {
		return step, false, nil
	}
	if err != nil {
		return step, false, fmt.Errorf("read operator resume: %w", err)
	}
	if !decidesStep(decision, step) || decision.ExecutionID == "" {
		return step, false, nil
	}
	switch step.StepID {
	case provisionBootstrapStep:
		claimed, named = claimBootstrapExecution(operation, step, decision.ExecutionID)
	case provisionRestoreStep:
		claimed, named = withNamedExecution(operation, step, "restore-execution", decision.ExecutionID)
	default:
		return step, false, nil
	}
	return claimed, named, nil
}

// claimBootstrapExecution also supplies the pinned revision and digest, which
// a delivery that never answered did not report.
func claimBootstrapExecution(operation store.OperationRecord, step store.OperationStep, executionID string) (store.OperationStep, bool) {
	var pinned struct {
		Bootstrap struct {
			Revision string `json:"revision"`
			Digest   string `json:"digest"`
		} `json:"bootstrap"`
	}
	if json.Unmarshal(step.Input, &pinned) != nil || pinned.Bootstrap.Revision == "" || pinned.Bootstrap.Digest == "" {
		return step, false
	}
	claimed, ok := withNamedExecution(operation, step, "bootstrap-execution", executionID)
	if !ok {
		return step, false
	}
	claimed.Output = provisionReadInput(map[string]any{"bootstrap_execution_ref": claimed.ExternalOperationRef,
		"revision": pinned.Bootstrap.Revision, "digest": pinned.Bootstrap.Digest})
	return claimed, true
}

// withNamedExecution takes everything but the ID from the recorded operation,
// so a name cannot point at another adapter or environment. A reference the
// step already recorded is kept, and a name that conflicts with it is refused.
func withNamedExecution(operation store.OperationRecord, step store.OperationStep, kind, executionID string) (store.OperationStep, bool) {
	if len(step.ExternalOperationRef) > 0 {
		return step, checkNamedExecution(step, executionID) == nil
	}
	step.ExternalOperationRef = provisionReadInput(map[string]any{"adapter_id": step.AdapterID, "environment_id": operation.Target.EnvironmentID,
		"resource_kind": kind, "external_id": executionID})
	return step, true
}
