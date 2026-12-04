package workflow

import (
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// runtimeIdentityCapabilityVersion is the capability version at which
// execution.unit.inspect reports runtime_id for a running unit and
// game.readiness.check reports the runtime_id its checks observed. server.start
// binds readiness to the started runtime, so it requires this version of both
// before it dispatches a unit start.
const runtimeIdentityCapabilityVersion = "2"

// runtimeIdentityStep names a planned step that must report runtime
// identity, with the capability it dispatches.
type runtimeIdentityStep struct{ stepID, capability string }

// runtimeIdentitySteps names the server.start steps that must report runtime
// identity, with the capability each one dispatches.
var runtimeIdentitySteps = []runtimeIdentityStep{
	{stepID: startVerifyRuntimeStep, capability: "execution.unit.inspect"},
	{stepID: startReadinessStep, capability: "game.readiness.check"},
}

// checkRuntimeIdentityCapabilities requires every runtime-identity step in
// steps to record the runtime-identity capability version.
func checkRuntimeIdentityCapabilities(steps []store.OperationStep) error {
	return checkRuntimeIdentityVersions(steps, runtimeIdentitySteps, "server.start")
}

// checkRuntimeIdentityVersions requires every step in required to record
// the runtime-identity capability version in steps. operationType names
// the operation in the error.
func checkRuntimeIdentityVersions(steps []store.OperationStep, required []runtimeIdentityStep, operationType string) error {
	planned := store.OperationRecord{Steps: steps}
	for _, step := range required {
		version := operationStep(planned, step.stepID).CapabilityVersion
		if version != runtimeIdentityCapabilityVersion {
			return fmt.Errorf("%s requires %s capability version %s, which reports runtime_id; step %q uses version %q",
				operationType, step.capability, runtimeIdentityCapabilityVersion, step.stepID, version)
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
