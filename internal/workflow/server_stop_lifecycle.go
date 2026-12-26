package workflow

import (
	"encoding/json"
	"errors"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func (w *ServerStopWorkflow) ProjectLifecycle(operation store.OperationRecord, current store.StoredLogicalServer) (store.LogicalServer, bool, error) {
	if !projectionTargets(operation, "server.stop", current.Record) {
		return store.LogicalServer{}, false, errors.New("server.stop lifecycle projection target mismatch")
	}
	next := current.Record
	saveStep := operationStep(operation, stopSaveGameStep)
	switch current.Record.LifecycleState {
	case protocolstate.ServerReady, protocolstate.ServerDegraded:
		return w.handleLifecycleRunning(next, operation, saveStep)
	case protocolstate.ServerStopping:
		return w.handleLifecycleStopping(next, operation, saveStep)
	}
	return current.Record, false, nil
}

// handleLifecycleRunning handles a server whose save was not sent yet. A stop
// that fails here never makes a degraded server ready again.
func (w *ServerStopWorkflow) handleLifecycleRunning(next store.LogicalServer, operation store.OperationRecord, saveStep store.OperationStep) (store.LogicalServer, bool, error) {
	if operation.Status == protocolstate.OperationFailed {
		if next.LifecycleState == protocolstate.ServerDegraded || stopFoundServerHealthy(operation, next.InstanceRef) {
			return next, false, nil
		}
		next.LifecycleState = protocolstate.ServerDegraded
		return next, true, nil
	}
	if saveStep.Status != protocolstate.StepPending {
		next.LifecycleState = protocolstate.ServerStopping
		next.DesiredState = "stopped"
		return next, true, nil
	}
	return next, false, nil
}

// stopFoundServerHealthy reports whether a failed stop gave no reason to doubt
// the server: the save was never sent, and each inspection that was sent saw
// the instance active and the unit running. Such a server stays ready: with
// recovery enabled, no operation brings a healthy server back from degraded.
func stopFoundServerHealthy(operation store.OperationRecord, instanceRef json.RawMessage) bool {
	if operationStep(operation, stopSaveGameStep).Attempt > 0 {
		return false
	}
	if operationStep(operation, stopInspectInstanceStep).Attempt > 0 && !instanceObservedActive(operation, stopInspectInstanceStep, instanceRef) {
		return false
	}
	return operationStep(operation, stopInspectUnitStep).Attempt == 0 || stopUnitObservedRunning(operation)
}

// handleLifecycleStopping handles the stopping state for server stop.
func (w *ServerStopWorkflow) handleLifecycleStopping(next store.LogicalServer, operation store.OperationRecord, saveStep store.OperationStep) (store.LogicalServer, bool, error) {
	return projectTerminal(next, operation.Status, terminalProjection{
		validResult: func() bool {
			return hasValidStopResult(operation.Result, operation.Target, next.InstanceRef, w.schemas)
		},
		invalidResult: "terminal server.stop result lacks exact save and termination evidence",
		succeeded:     protocolstate.ServerStopped, desired: "stopped", failed: protocolstate.ServerFailed,
	})
}

func hasValidStopResult(raw json.RawMessage, target store.OperationTarget, instanceRef json.RawMessage, schemas schemaRuntime) bool {
	var result lifecycleResultDocument
	if json.Unmarshal(raw, &result) != nil || !resultNamesTarget(result, "server.stop", protocolstate.ServerStopped, target) {
		return false
	}
	return resultBindsInstance(result.OperationData.InstanceRef, target.InstanceRef, instanceRef) &&
		schemas.ValidateJSON("urn:gameserver-controller:"+schemas.ProtocolVersion()+":operations:server-stop-result", raw) == nil
}
