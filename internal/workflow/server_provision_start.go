package workflow

import (
	"encoding/json"
	"errors"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// handleLifecycleDestroyed starts the replacement of a destroyed server
// (lifecycle.md 5.7) exactly as provisioning an unprovisioned one, but only
// for a request that may start from the destroyed state. The server stays
// destroyed while a planned readback verifies the backup: no instance is
// being created yet, and a refused backup leaves nothing to recover.
func (w *ServerProvisionWorkflow) handleLifecycleDestroyed(next store.LogicalServer, operation store.OperationRecord) (store.LogicalServer, bool, error) {
	var request provisionRequest
	if json.Unmarshal(operation.RequestSnapshot.Parameters, &request) != nil {
		return store.LogicalServer{}, false, errors.New("persisted provision request cannot be decoded")
	}
	if refusal := provisionStartRefusal(next, request); refusal != "" {
		return store.LogicalServer{}, false, errors.New(refusal)
	}
	if restorePlanUsesReadbacks(operation) && operationStep(operation, provisionCreateStep).Attempt == 0 {
		return next, false, nil
	}
	return w.handleLifecycleUnprovisioned(next, operation)
}

// provisionRestoreBegan reports whether the plan restores a backup and has
// dispatched that restore.
func provisionRestoreBegan(operation store.OperationRecord) bool {
	restore := operationStep(operation, provisionRestoreStep)
	return restore.StepID != "" && restore.Status != protocolstate.StepPending
}

// handleLifecycleRestoring handles the restoring state (lifecycle.md 5.1,
// step 7) until the execution unit of the restored world is started.
func (w *ServerProvisionWorkflow) handleLifecycleRestoring(next store.LogicalServer, operation store.OperationRecord) (store.LogicalServer, bool, error) {
	if operation.Status == protocolstate.OperationFailed {
		next.LifecycleState = protocolstate.ServerFailed
		return next, true, nil
	}
	if operationStep(operation, provisionStartUnitStep).Status != protocolstate.StepPending && !provisionRestoreSucceeded(operation) {
		return store.LogicalServer{}, false, errors.New("server.provision cannot start before the selected backup is restored")
	}
	return provisionStarting(next, operation)
}

// provisionStarting moves a prepared server to starting once its execution
// unit start is dispatched, under the generation this provision assigned.
func provisionStarting(next store.LogicalServer, operation store.OperationRecord) (store.LogicalServer, bool, error) {
	if operationStep(operation, provisionStartUnitStep).Status == protocolstate.StepPending {
		return next, false, nil
	}
	if !provisionInstallSucceeded(operation) {
		return store.LogicalServer{}, false, errors.New("server.provision cannot start before the exact game release is installed")
	}
	next.LifecycleState = protocolstate.ServerStarting
	next.DataGenerationID = provisionDataGeneration(operation.OperationID)
	next.DataGenerationStatus = "known"
	return next, true, nil
}

// provisionStartRefusal explains why server.provision may not start from the
// stored server, or returns "" when it may. A provision starts from an
// unprovisioned server, or replaces a destroyed one. A replacement must
// restore a selected verified backup (lifecycle.md 5.7). Neither may have an
// attached instance.
func provisionStartRefusal(server store.LogicalServer, request provisionRequest) string {
	if len(server.InstanceRef) != 0 {
		return "server.provision requires an unprovisioned logical server without an attached instance"
	}
	switch server.LifecycleState {
	case protocolstate.ServerUnprovisioned:
		return ""
	case protocolstate.ServerDestroyed:
		if request.RestoreBackup == "" {
			return "server.provision of a destroyed logical server requires a verified restore backup"
		}
		return ""
	}
	return "server.provision requires an unprovisioned logical server without an attached instance"
}
