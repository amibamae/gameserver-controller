package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

var errRestoreReadbackRequestRefs = errors.New("restore readback cannot use request-supplied secret references")

// SecretReferencesForStep grants only the trusted storage profile's opaque
// references, and only to its exact recorded restore readback attempt.
func (w *ServerRestoreWorkflow) SecretReferencesForStep(ctx context.Context, operation store.OperationRecord, step store.OperationStep) ([]adapter.SecretReference, error) {
	if !isRestoreReadback(step) {
		return nil, nil
	}
	if !restoreReadbackClaimMatches(operation, step) {
		return nil, errors.New("restore storage references require the exact running readback attempt")
	}
	if len(operation.RequestSnapshot.SecretRefs) != 0 {
		return nil, errRestoreReadbackRequestRefs
	}
	check, err := w.loadRestorePrecondition(ctx, operation, step)
	if err != nil {
		return nil, err
	}
	if err := w.checkRestoreReadback(ctx, check); err != nil {
		return nil, err
	}
	return cloneRestoreReadbackReferences(w.schemas, check.profile.ReadbackSecretRefs)
}

func restoreReadbackClaimMatches(operation store.OperationRecord, supplied store.OperationStep) bool {
	if operation.Status != protocolstate.OperationRunning || operation.CurrentStepID == nil || *operation.CurrentStepID != supplied.StepID {
		return false
	}
	recorded := operationStep(operation, supplied.StepID)
	if !isRestoreReadback(recorded) || !streamAttempt(recorded, protocolstate.StepRunning) || !streamAttempt(supplied, protocolstate.StepRunning) {
		return false
	}
	return recorded.Attempt == supplied.Attempt && recorded.AdapterID == supplied.AdapterID &&
		recorded.CapabilityVersion == supplied.CapabilityVersion && equalJSON(effectiveStepInput(recorded), effectiveStepInput(supplied))
}

func cloneRestoreReadbackReferences(schemas schemaRuntime, refs []adapter.SecretReference) ([]adapter.SecretReference, error) {
	cloned := slices.Clone(refs)
	schema := "urn:gameserver-controller:" + schemas.ProtocolVersion() + ":common:secret-reference"
	seen := make(map[string]struct{}, len(cloned))
	for i, ref := range cloned {
		raw, err := json.Marshal(ref)
		if err != nil || schemas.ValidateJSON(schema, raw) != nil {
			return nil, errors.New("trusted restore storage reference is invalid")
		}
		_, name, _ := strings.Cut(ref.SecretRef, "://")
		if strings.TrimSpace(name) == "" {
			return nil, errors.New("trusted restore storage reference is invalid")
		}
		if !slices.Equal(ref.PermissionScope, []string{"storage.backup.read"}) {
			return nil, errors.New("trusted restore storage reference must be scoped to backup read")
		}
		if _, duplicate := seen[ref.SecretRef]; duplicate {
			return nil, errors.New("trusted restore storage references contain a duplicate")
		}
		seen[ref.SecretRef] = struct{}{}
		cloned[i].PermissionScope = slices.Clone(ref.PermissionScope)
	}
	return cloned, nil
}
