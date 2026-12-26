package workflow

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// This file decides whether readiness after the restart is fresh enough to
// re-register the backend. A listening port, an old Done line or a result
// for the previous runtime cannot pass: every required check must pass, the
// evaluation must follow the readiness dispatch, and the observation must
// name the runtime the post-restart inspection reported.

// recoverFreshReadiness returns the controller readiness assertion when the
// stored readiness evidence proves the restarted runtime ready now.
func (w *ServerRecoverWorkflow) recoverFreshReadiness(operation store.OperationRecord, server store.LogicalServer) (json.RawMessage, error) {
	assertion, err := buildReadinessAssertionAt(w.schemas, operation, server, recoverReadinessStep, w.ttl, w.clock())
	if err != nil {
		return nil, err
	}
	restarted, err := recoverStartedRuntime(operation)
	if err != nil {
		return nil, err
	}
	if err := checkReadinessFollowsStart(operationStep(operation, recoverReadinessStep).Output, restarted); err != nil {
		return nil, err
	}
	return assertion, nil
}

// recoverStartedRuntime is the restart attempt readiness must prove: the
// readiness dispatch, less the clock-skew allowance, and the new runtime.
func recoverStartedRuntime(operation store.OperationRecord) (startedRuntime, error) {
	dispatchedAt := recoverReadinessDispatch(operationStep(operation, recoverReadinessStep))
	if dispatchedAt == nil || dispatchedAt.IsZero() {
		return startedRuntime{}, errors.New("readiness step has no recorded dispatch time")
	}
	inspection, fresh := recoverNewRuntime(operation)
	if !fresh {
		return startedRuntime{}, errors.New("unit inspection after the restart did not report the restarted runtime")
	}
	return startedRuntime{notBefore: dispatchedAt.Add(-readinessClockSkew), runtimeID: inspection.RuntimeID}, nil
}

// registeredAssertion is the readiness assertion the registration sends.
type registeredAssertion struct {
	ObservedAt string `json:"observed_at"`
	ExpiresAt  string `json:"expires_at"`
}

// checkRegisteredAssertion requires the assertion in the resolved
// registration input to carry the readiness observation time and to be
// unexpired now.
func checkRegisteredAssertion(operation store.OperationRecord, step store.OperationStep, now time.Time) error {
	var sent registeredAssertion
	if json.Unmarshal(stepField(step.ResolvedInput, "readiness_assertion"), &sent) != nil {
		return errors.New("registration carries no readiness assertion")
	}
	observed := stepField(operationStep(operation, recoverReadinessStep).Output, "observed_at")
	if !equalJSON(quotedJSON(sent.ObservedAt), observed) {
		return errors.New("registration readiness assertion does not carry the readiness observation time")
	}
	if !observedBefore(sent.ObservedAt, mustParseTime(sent.ExpiresAt)) || observedBefore(sent.ExpiresAt, now) {
		return errors.New("registration readiness assertion expired before the backend could be registered")
	}
	return nil
}

// checkRecoverRegister is the gate before routing returns: the server must
// be validating, readiness fresh for the new runtime, the assertion
// sent with the registration current, and all evidence so far in order.
func checkRecoverRegister(c recoverCheck) error {
	if err := requireState(c.server, "registration requires the validating server", protocolstate.ServerValidating); err != nil {
		return err
	}
	if _, err := c.workflow.recoverFreshReadiness(c.operation, c.server); err != nil {
		return refuseRecovery("Fresh readiness of the restarted runtime was not proven (" + err.Error() + "); the backend stays drained.")
	}
	if err := checkRegisteredAssertion(c.operation, c.step, c.workflow.clock()); err != nil {
		return refuseRecovery("The readiness assertion for re-registration is not current (" + err.Error() + "); the backend stays drained.")
	}
	if err := checkEventOrder(recoverEvents(c.operation)[:eventsBeforeRegister]); err != nil {
		return refuseRecovery("The recovery evidence is out of order (" + err.Error() + "); the backend stays drained.")
	}
	return nil
}
