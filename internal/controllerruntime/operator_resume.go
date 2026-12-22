package controllerruntime

import (
	"context"
	"errors"

	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

// applyOperatorResumes sends each held operation whose exact hold an operator
// has decided back to reconciliation. It makes no adapter call. A refused
// resume leaves the operation, its lock and its capacity as they were, and
// the next start tries it again.
func (r *Runtime) applyOperatorResumes(ctx context.Context, log func(string, map[string]any)) {
	operations, err := r.Store.ListRecoverableOperations()
	if err != nil {
		log("operator resumes not read", map[string]any{"error": err.Error()})
		return
	}
	for _, operation := range operations {
		r.applyOperatorResume(ctx, operation.Record, log)
	}
}

func (r *Runtime) applyOperatorResume(ctx context.Context, operation store.OperationRecord, log func(string, map[string]any)) {
	decision, err := r.Store.LatestOperatorResume(operation.OperationID)
	if errors.Is(err, store.ErrOperatorResumeNotFound) {
		return
	}
	if err != nil {
		log("operator resumes not read", map[string]any{"operation_id": operation.OperationID, "error": err.Error()})
		return
	}
	if !workflow.DecidesHold(decision, operation) {
		return
	}
	fields := map[string]any{"operation_id": operation.OperationID, "step_id": decision.StepID, "operator": decision.Operator}
	if _, err := r.Engine.Resume(ctx, decision.Operator, operation.OperationID); err != nil {
		fields["error"] = err.Error()
		log("operator resume refused", fields)
		return
	}
	log("operator resume applied", fields)
}
