package workflow

import (
	"errors"
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// runtimeIdentityCapabilityVersion is the capability version at which
// execution.unit.inspect reports runtime_id for a running unit and
// game.readiness.check reports the runtime_id its checks observed. Readiness after
// a unit start is bound to the started runtime, so a plan with a unit start
// requires this version of both.
const runtimeIdentityCapabilityVersion = "2"

// runtimeIdentityStep names a planned step that must report runtime
// identity, with the capability it dispatches.
type runtimeIdentityStep struct{ stepID, capability string }

// checkRuntimeIdentityCapabilities requires every runtime-identity step of a
// server.start plan to record the runtime-identity capability version.
func checkRuntimeIdentityCapabilities(steps []store.OperationStep) error {
	return startReadiness.checkCapabilities(steps)
}

// startWithoutRuntimeIdentity reports a unit start that was refused because the
// planned evidence could not name the runtime.
const startWithoutRuntimeIdentity = "The selected execution or game capability does not report runtime identity; no runtime start was issued."

// runtimeIdentityError is a plan whose evidence cannot name the started runtime.
type runtimeIdentityError struct{ message string }

func (e runtimeIdentityError) Error() string { return e.message }

// startNeverIssued reports whether a unit start was refused with cause because
// its plan cannot name the started runtime, before it was ever dispatched. The
// planned versions never change, so such an operation can only fail.
func startNeverIssued(start store.OperationStep, cause error) bool {
	var refused runtimeIdentityError
	return start.Attempt == 0 && errors.As(cause, &refused)
}

// checkCapabilities requires both steps that prove the started unit ready to
// record the runtime-identity capability version in steps.
func (r startedReadiness) checkCapabilities(steps []store.OperationStep) error {
	return checkRuntimeIdentityVersions(steps, []runtimeIdentityStep{
		{stepID: r.inspectStep, capability: "execution.unit.inspect"},
		{stepID: r.readinessStep, capability: "game.readiness.check"},
	}, r.operationType)
}

// checkRuntimeIdentityVersions requires every step in required to record
// the runtime-identity capability version in steps. operationType names
// the operation in the error.
func checkRuntimeIdentityVersions(steps []store.OperationStep, required []runtimeIdentityStep, operationType string) error {
	planned := store.OperationRecord{Steps: steps}
	for _, step := range required {
		version := operationStep(planned, step.stepID).CapabilityVersion
		if version != runtimeIdentityCapabilityVersion {
			return runtimeIdentityError{fmt.Sprintf("%s requires %s capability version %s, which reports runtime_id; step %q uses version %q",
				operationType, step.capability, runtimeIdentityCapabilityVersion, step.stepID, version)}
		}
	}
	return nil
}

// requireRuntimeIdentity returns planned steps only when they were encoded
// without error and record the runtime-identity capability versions.
func requireRuntimeIdentity(steps []store.OperationStep, err error) ([]store.OperationStep, error) {
	if err != nil {
		return nil, err
	}
	if err := checkRuntimeIdentityCapabilities(steps); err != nil {
		return nil, err
	}
	return steps, nil
}
