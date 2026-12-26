package workflow

import (
	"context"
	"encoding/json"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// recoverBackendState is a proxy backend inspection.
type recoverBackendState struct {
	Target            json.RawMessage `json:"target"`
	RegistrationState string          `json:"registration_state"`
	Routability       string          `json:"routability"`
	ObservedAt        string          `json:"observed_at"`
}

// reconcileRegister resolves an accepted or unknown registration with one
// read-only inspection of the recorded backend. The proxy routes to a backend
// only after its own health check passes, which can be shortly after it
// registered the backend. A routable backend completes the step and a
// registered one that is not routable yet stays pending, but only while the
// readiness assertion sent with the registration is current, which also
// bounds the polling. Anything else needs an operator. The registration is
// never sent again.
func (w *ServerRecoverWorkflow) reconcileRegister(ctx context.Context, operation store.OperationRecord, step store.OperationStep) Resolution {
	needsOperator := Resolution{State: ResolutionNeedsOperator, ExternalOperationRef: step.ExternalOperationRef}
	observed, ok := w.observeRegisteredBackend(ctx, operation, step)
	if !ok || checkRegisteredAssertion(operation, step, w.clock()) != nil {
		return needsOperator
	}
	switch observed.Routability {
	case "routable":
		output := registeredBackendOutput(observed)
		// Completing the step without proof of the whole recovery would fail
		// the operation while the backend is routable.
		if w.ValidateCompletion(ctx, withRegisterOutput(operation, step.StepID, output)) != nil {
			return needsOperator
		}
		return Resolution{State: ResolutionCompleted, Output: output, ExternalOperationRef: step.ExternalOperationRef}
	case "not_routable":
		return Resolution{State: ResolutionPending, ExternalOperationRef: step.ExternalOperationRef}
	}
	return needsOperator
}

// observeRegisteredBackend returns the inspection only when it shows the
// exact recorded backend registered at a time that can support this
// registration. Any failure returns false, so the caller asks for an operator.
func (w *ServerRecoverWorkflow) observeRegisteredBackend(ctx context.Context, operation store.OperationRecord, step store.OperationStep) (recoverBackendState, bool) {
	target := stepField(step.ResolvedInput, "target")
	if step.CapabilityName != "integration.proxy.backend.register" || step.StartedAt == nil || !isObject(target) {
		return recoverBackendState{}, false
	}
	probedAt := w.clock()
	observed, ok := w.inspectBackend(ctx, operation, step, target)
	if !ok || observed.RegistrationState != "registered" || !equalJSON(observed.Target, target) {
		return recoverBackendState{}, false
	}
	return observed, w.registerObservationTimely(observed.ObservedAt, step, probedAt)
}

// inspectBackend calls the inspect capability of the registration's own
// adapter. The plan pins no inspect version, so the capability is identified
// by what makes the call safe: the adapter, its category, the name (unique
// within an adapter), read-only, and the exact protocol schemas. Those schemas
// fix what the answer means, whatever version the adapter gives it.
func (w *ServerRecoverWorkflow) inspectBackend(ctx context.Context, operation store.OperationRecord, step store.OperationStep, target json.RawMessage) (recoverBackendState, bool) {
	version := w.schemas.ProtocolVersion()
	capability, err := exactCapability(w.adapters, step.AdapterID, adapter.CategoryIntegration, "integration.proxy.backend.inspect",
		capabilitySchemaURI(version, "integrations:proxy-backend-inspect", "-input"),
		capabilitySchemaURI(version, "integrations:proxy-backend-inspect", "-output"), false)
	if err != nil {
		return recoverBackendState{}, false
	}
	input, err := json.Marshal(map[string]json.RawMessage{"target": target})
	if err != nil {
		return recoverBackendState{}, false
	}
	probe := unitProbe{
		operation: operation, step: step, inspect: store.OperationStep{AdapterID: step.AdapterID, Input: input},
		requestID: reconcileRequestID(operation.OperationID, step.StepID, "reconcile-register", step.Attempt),
	}
	response, err := invokeUnitProbe(ctx, w.adapters, capability.Name, probe)
	if err != nil || !completedProbeResponse(response, probe.requestID) {
		return recoverBackendState{}, false
	}
	var observed recoverBackendState
	if w.schemas.ValidateJSON(capability.OutputSchemaURI, response.Result.Output) != nil || json.Unmarshal(response.Result.Output, &observed) != nil {
		return recoverBackendState{}, false
	}
	return observed, true
}

// registerObservationTimely requires an observation made after the
// registration was dispatched, by this inspection (less the clock-skew
// allowance), before the readiness assertion expires, and not in the future.
func (w *ServerRecoverWorkflow) registerObservationTimely(raw string, step store.OperationStep, probedAt time.Time) bool {
	var sent registeredAssertion
	if json.Unmarshal(stepField(step.ResolvedInput, "readiness_assertion"), &sent) != nil {
		return false
	}
	if observedBefore(raw, *step.StartedAt) || observedBefore(raw, probedAt.Add(-readinessClockSkew)) {
		return false
	}
	return observedBefore(raw, mustParseTime(sent.ExpiresAt)) && !mustParseTime(raw).After(w.clock())
}

// registeredBackendOutput is the registration output that the inspection of
// a registered and routable backend confirms.
func registeredBackendOutput(observed recoverBackendState) json.RawMessage {
	// The map holds strings and a target decoded from valid JSON, so encoding
	// it cannot fail.
	output, _ := json.Marshal(map[string]any{
		"target": observed.Target, "request_outcome": "confirmed", "registration_state": observed.RegistrationState,
		"routability": observed.Routability, "observed_at": observed.ObservedAt,
	})
	return output
}

// withRegisterOutput returns a copy of operation as it will be once the
// registration step has succeeded with output.
func withRegisterOutput(operation store.OperationRecord, stepID string, output json.RawMessage) store.OperationRecord {
	operation.Steps = append([]store.OperationStep(nil), operation.Steps...)
	for i := range operation.Steps {
		if operation.Steps[i].StepID == stepID {
			operation.Steps[i].Status = protocolstate.StepSucceeded
			operation.Steps[i].Output = output
		}
	}
	return operation
}
