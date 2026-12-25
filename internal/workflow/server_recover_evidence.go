package workflow

import (
	"encoding/json"
	"time"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// This file reads the stored server.recover step evidence. Every reader
// binds the evidence to the exact target, unit and release this plan pinned.

type recoverHealthObservation struct {
	ServerID      string          `json:"server_id"`
	EnvironmentID string          `json:"environment_id"`
	InstanceRef   json.RawMessage `json:"instance_ref"`
	GameReleaseID string          `json:"game_release_id"`
	Health        string          `json:"health"`
}

// recoverUnitInspection is a restart-capable unit inspection: it names the
// host target and release with the runtime incarnation.
type recoverUnitInspection struct {
	UnitRef    json.RawMessage `json:"unit_ref"`
	State      string          `json:"state"`
	ObservedAt string          `json:"observed_at"`
	RuntimeID  string          `json:"runtime_id"`
	ReleaseRef string          `json:"release_ref"`
	Target     json.RawMessage `json:"target"`
}

type recoverProxyObservation struct {
	Target            json.RawMessage `json:"target"`
	RequestOutcome    string          `json:"request_outcome"`
	RegistrationState string          `json:"registration_state"`
	Routability       string          `json:"routability"`
	ObservedAt        string          `json:"observed_at"`
}

type recoverSaveObservation struct {
	Target     json.RawMessage `json:"target"`
	ReleaseID  string          `json:"release_id"`
	Outcome    string          `json:"outcome"`
	ObservedAt string          `json:"observed_at"`
	SavedAt    string          `json:"saved_at"`
}

type recoverRestartOutput struct {
	UnitRef           json.RawMessage `json:"unit_ref"`
	Target            json.RawMessage `json:"target"`
	ReleaseID         string          `json:"release_id"`
	PreviousRuntimeID string          `json:"previous_runtime_id"`
	RuntimeID         string          `json:"runtime_id"`
	Outcome           string          `json:"outcome"`
	State             string          `json:"state"`
	CleanStop         bool            `json:"clean_stop_confirmed"`
	ForceUsed         bool            `json:"force_used"`
	ObservedAt        string          `json:"observed_at"`
}

// recoverPinned is what the plan pinned in the restart step's template.
type recoverPinned struct {
	UnitRef   json.RawMessage `json:"unit_ref"`
	Target    json.RawMessage `json:"target"`
	ReleaseID string          `json:"release_id"`
}

func recoverPinnedTarget(operation store.OperationRecord) recoverPinned {
	var pinned recoverPinned
	// An undecodable template leaves every field empty, which no evidence
	// matches, so the callers fail closed.
	_ = json.Unmarshal(operationStep(operation, recoverRestartStep).Input, &pinned)
	return pinned
}

// recoverHealthOutput returns the health observation when it names the
// exact server, environment, instance and release the check asked about.
func recoverHealthOutput(operation store.OperationRecord) (recoverHealthObservation, bool) {
	observation, err := plannedStepOutput[recoverHealthObservation](operation, recoverHealthStep, "health check output is missing")
	if err != nil {
		return recoverHealthObservation{}, false
	}
	var asked recoverHealthObservation
	if json.Unmarshal(operationStep(operation, recoverHealthStep).Input, &asked) != nil {
		return recoverHealthObservation{}, false
	}
	return observation, recoverHealthNamesRequest(observation, asked)
}

func recoverHealthNamesRequest(observation, asked recoverHealthObservation) bool {
	sameServer := observation.ServerID == asked.ServerID && observation.EnvironmentID == asked.EnvironmentID
	return sameServer && equalJSON(observation.InstanceRef, asked.InstanceRef) && observation.GameReleaseID == asked.GameReleaseID
}

// recoverUnitOutput returns a unit inspection that names the exact pinned
// unit, host target and release.
func recoverUnitOutput(operation store.OperationRecord, stepID string) (recoverUnitInspection, bool) {
	inspection, err := plannedStepOutput[recoverUnitInspection](operation, stepID, "execution unit inspection output is missing")
	if err != nil {
		return recoverUnitInspection{}, false
	}
	pinned := recoverPinnedTarget(operation)
	sameUnit := equalJSON(inspection.UnitRef, pinned.UnitRef) && equalJSON(inspection.Target, pinned.Target)
	return inspection, sameUnit && inspection.ReleaseRef == pinned.ReleaseID
}

// recoverExpectedRuntime returns the runtime the pre-restart inspection
// observed running, which the restart must replace.
func recoverExpectedRuntime(operation store.OperationRecord) (recoverUnitInspection, bool) {
	inspection, bound := recoverUnitOutput(operation, recoverInspectRuntimeStep)
	return inspection, bound && inspection.State == "running" && inspection.RuntimeID != ""
}

// recoverProxyOutput returns a proxy observation of stepID that names the
// exact planned backend target.
func recoverProxyOutput(operation store.OperationRecord, stepID string) (recoverProxyObservation, bool) {
	observation, err := plannedStepOutput[recoverProxyObservation](operation, stepID, "proxy output is missing")
	if err != nil {
		return recoverProxyObservation{}, false
	}
	return observation, equalJSON(observation.Target, stepField(operationStep(operation, stepID).Input, "target"))
}

// recoverDrainConfirmed reports whether the proxy confirmed the exact
// backend draining and not routable.
func recoverDrainConfirmed(operation store.OperationRecord) bool {
	drain, _ := recoverProxyOutput(operation, recoverDrainStep)
	return drain.RequestOutcome == "confirmed" && recoverBackendDrained(operation, recoverDrainStep)
}

// recoverBackendDrained reports whether the proxy answered stepID with the
// exact backend draining and not routable, whatever the request's outcome.
func recoverBackendDrained(operation store.OperationRecord, stepID string) bool {
	answer, bound := recoverProxyOutput(operation, stepID)
	return bound && answer.RegistrationState == "draining" && answer.Routability == "not_routable"
}

// recoverRegisterConfirmed reports whether the proxy confirmed the exact
// backend registered and routable.
func recoverRegisterConfirmed(operation store.OperationRecord) bool {
	register, bound := recoverProxyOutput(operation, recoverRegisterStep)
	confirmed := register.RequestOutcome == "confirmed" && register.RegistrationState == "registered"
	return bound && confirmed && register.Routability == "routable"
}

// recoverSaveOutput returns a confirmed game save that names the pinned
// target and release.
func recoverSaveOutput(operation store.OperationRecord) (recoverSaveObservation, bool) {
	save, err := plannedStepOutput[recoverSaveObservation](operation, recoverSaveStep, "game save output is missing")
	if err != nil || save.Outcome != "confirmed" {
		return recoverSaveObservation{}, false
	}
	if _, err := time.Parse(time.RFC3339Nano, save.SavedAt); err != nil {
		return recoverSaveObservation{}, false
	}
	pinned := recoverPinnedTarget(operation)
	return save, equalJSON(save.Target, pinned.Target) && save.ReleaseID == pinned.ReleaseID
}

// recoverRestartOutputOf returns a completed restart of the exact pinned
// unit that cleanly stopped the expected runtime without force and reports
// a different running runtime.
func recoverRestartOutputOf(operation store.OperationRecord) (recoverRestartOutput, bool) {
	restart, err := plannedStepOutput[recoverRestartOutput](operation, recoverRestartStep, "restart output is missing")
	if err != nil {
		return recoverRestartOutput{}, false
	}
	expected, ok := recoverExpectedRuntime(operation)
	return restart, ok && restartReplacedRuntime(restart, expected.RuntimeID) && restartNamesPinned(restart, recoverPinnedTarget(operation))
}

func restartReplacedRuntime(restart recoverRestartOutput, expectedRuntimeID string) bool {
	completed := restart.Outcome == "completed" && restart.State == "running" && restart.CleanStop && !restart.ForceUsed
	return completed && restart.PreviousRuntimeID == expectedRuntimeID && restart.RuntimeID != "" && restart.RuntimeID != expectedRuntimeID
}

func restartNamesPinned(restart recoverRestartOutput, pinned recoverPinned) bool {
	return equalJSON(restart.UnitRef, pinned.UnitRef) && equalJSON(restart.Target, pinned.Target) && restart.ReleaseID == pinned.ReleaseID
}

// recoverNewRuntime returns the post-restart inspection when it reports the
// exact runtime the restart reported, running on the pinned unit.
func recoverNewRuntime(operation store.OperationRecord) (recoverUnitInspection, bool) {
	restart, completed := recoverRestartOutputOf(operation)
	inspection, bound := recoverUnitOutput(operation, recoverVerifyRuntimeStep)
	confirmed := completed && bound && inspection.State == "running"
	return inspection, confirmed && inspection.RuntimeID == restart.RuntimeID
}
