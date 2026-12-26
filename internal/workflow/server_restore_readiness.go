package workflow

import (
	"encoding/json"
	"errors"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// restoreReadiness names the steps that prove a runtime ready after
// start_after_restore started it.
var restoreReadiness = startedReadiness{operationType: "server.restore", inspectStep: restoreVerifyRuntimeStep, readinessStep: restoreReadinessStep,
	dispatchedAt: readinessDispatch}

// checkRestoreReadinessCapabilities requires a restore that starts the runtime
// to pin the capability versions that report runtime identity. A restore that
// leaves the runtime stopped needs neither.
func checkRestoreReadinessCapabilities(parameters serverRestoreParameters, steps []store.OperationStep) error {
	if !parameters.StartAfterRestore {
		return nil
	}
	return restoreReadiness.checkCapabilities(steps)
}

// validateRestoreStartCompletion requires a requested start to be confirmed on
// the exact unit, and fresh readiness of the runtime it started.
func (w *ServerRestoreWorkflow) validateRestoreStartCompletion(parameters serverRestoreParameters, operation store.OperationRecord, server store.LogicalServer, profile ServerRestoreProfile) error {
	if !parameters.StartAfterRestore {
		return nil
	}
	if !restoreRuntimeConfirmed(operation, profile.UnitRef) {
		return errors.New("server.restore runtime start was not confirmed on the exact unit")
	}
	_, err := restoreReadiness.assertion(w.schemas, operation, server, w.assertionTTL)
	return err
}

// restoreRuntimeConfirmed reports whether the start succeeded and the
// inspection after it found the exact unit running.
func restoreRuntimeConfirmed(operation store.OperationRecord, unitRef json.RawMessage) bool {
	verify, err := restoreRuntimeInspection(operation, restoreVerifyRuntimeStep)
	if err != nil || operationStep(operation, restoreStartStep).Status != protocolstate.StepSucceeded {
		return false
	}
	return verify.State == "running" && equalJSON(verify.UnitRef, unitRef)
}
