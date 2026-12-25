package workflow

import (
	"encoding/json"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// setRawField returns the JSON object raw with field replaced by value.
func setRawField(raw json.RawMessage, field, value string) json.RawMessage {
	var decoded map[string]json.RawMessage
	// The callers pass fixture objects and raw JSON values, so neither call
	// can fail; a mistake would leave an output no schema accepts.
	_ = json.Unmarshal(raw, &decoded)
	decoded[field] = json.RawMessage(value)
	encoded, _ := json.Marshal(decoded)
	return encoded
}

// recoverProgress is an operation whose drain, and optionally registration,
// step has the given status.
func recoverProgress(status protocolstate.OperationStatus, drain, register protocolstate.StepStatus, outcome string) store.OperationRecord {
	operation := store.OperationRecord{Status: status, Steps: []store.OperationStep{
		{StepID: recoverDrainStep, Status: drain, Input: json.RawMessage(`{"target":` + recoverTestProxyTarget + `}`)},
		{StepID: recoverRegisterStep, Status: register},
	}}
	if outcome != "" {
		operation.Steps[0].Output = json.RawMessage(`{"target":` + recoverTestProxyTarget + `,"request_outcome":"` + outcome + `"}`)
	}
	return operation
}

// TestRecoverProjectionAroundDrain pins the state each drain and
// registration status moves a ready, degraded or draining server to. An
// empty want means the server keeps its state.
func TestRecoverProjectionAroundDrain(t *testing.T) {
	const (
		ready, degraded, draining = protocolstate.ServerReady, protocolstate.ServerDegraded, protocolstate.ServerDraining
		running, failed           = protocolstate.OperationRunning, protocolstate.OperationFailed
		pending, succeeded        = protocolstate.StepPending, protocolstate.StepSucceeded
	)
	tests := []struct {
		name      string
		from      protocolstate.ServerState
		operation store.OperationRecord
		want      protocolstate.ServerState
	}{
		{"ready, drain not claimed", ready, recoverProgress(running, pending, pending, ""), ""},
		{"ready, failed before the drain", ready, recoverProgress(failed, pending, pending, ""), ""},
		{"ready, drain in flight", ready, recoverProgress(running, protocolstate.StepRunning, pending, ""), degraded},
		{"ready, registering", ready, recoverProgress(running, succeeded, protocolstate.StepRunning, "confirmed"), ""},
		{"ready, registration failed", ready, recoverProgress(failed, succeeded, succeeded, "confirmed"), degraded},
		{"degraded, drain not claimed", degraded, recoverProgress(running, pending, pending, ""), ""},
		{"degraded, drain in flight", degraded, recoverProgress(running, protocolstate.StepRunning, pending, ""), ""},
		{"degraded, drain never sent", degraded, recoverProgress(failed, protocolstate.StepFailed, pending, ""), ""},
		{"degraded, drain rejected", degraded, recoverProgress(running, succeeded, pending, "rejected"), ""},
		{"degraded, failed after the rejection", degraded, recoverProgress(failed, succeeded, pending, "rejected"), ""},
		{"degraded, drain confirmed", degraded, recoverProgress(running, succeeded, pending, "confirmed"), draining},
		{"degraded, drain accepted", degraded, recoverProgress(running, succeeded, pending, "accepted"), draining},
		{"degraded, drain output missing", degraded, recoverProgress(running, succeeded, pending, ""), draining},
		{"degraded, drain pending at the proxy", degraded, recoverProgress(protocolstate.OperationWaiting, protocolstate.StepWaiting, pending, ""), draining},
		{"degraded, drain unknown", degraded, recoverProgress(protocolstate.OperationReconciling, protocolstate.StepOutcomeUnknown, pending, ""), draining},
		{"degraded after registration failed", degraded, recoverProgress(failed, succeeded, succeeded, "confirmed"), ""},
		{"draining, failed", draining, recoverProgress(failed, succeeded, pending, "confirmed"), protocolstate.ServerFailed},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state, changed := recoverProjections[test.from](test.operation)
			if changed != (test.want != "") || (changed && state != test.want) {
				t.Fatalf("projection = %s, %t; want %q", state, changed, test.want)
			}
			if changed && !protocolstate.CanTransitionServer(test.from, state) {
				t.Fatalf("illegal transition %s -> %s", test.from, state)
			}
		})
	}
}
