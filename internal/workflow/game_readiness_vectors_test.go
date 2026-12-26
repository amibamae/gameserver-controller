package workflow

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Requirement (protocol/conformance/requirements.md, Adapter and
// Lifecycle): only one fresh, target-bound pass for every declared check
// permits ready, and readiness for a start proves that start attempt. Vectors:
// game-readiness-unknown-blocks-ready.json, lifecycle-required-readiness-set.json
// and game-readiness-start-bound-evidence.json.
//
// The published observations are judged by the controller's own readiness
// checks one second after they were made. The tests compare whether ready is
// permitted. The vectors' reason names (block_reason, error_code) are not
// produced by this code, so the controller's own exact messages are pinned.

const vectorReadinessTTL = time.Minute

const (
	vectorReadinessUnbound = "readiness evidence is not bound to the requested server, release, and managed instance"
	vectorReadinessCount   = "readiness evidence must contain exactly one result for every required check"
	vectorReadinessSchema  = "readiness observation does not match protocol schema: "
)

// vectorReadinessOperation is a server.start whose readiness step answered
// request with observation, and the server that request names.
func vectorReadinessOperation(t *testing.T, version string, request, observation json.RawMessage) (store.OperationRecord, store.LogicalServer) {
	t.Helper()
	var asked readinessCheckInput
	if err := json.Unmarshal(request, &asked); err != nil {
		t.Fatal(err)
	}
	operation := store.OperationRecord{
		OperationID: "start-operation", OperationType: "server.start", ProtocolVersion: version,
		Target: store.OperationTarget{ServerID: asked.ServerID, EnvironmentID: asked.EnvironmentID},
		Steps: []store.OperationStep{{
			StepID: startReadinessStep, StepType: "game.readiness.check", Status: protocolstate.StepSucceeded,
			AdapterID: "game.paper", CapabilityName: "game.readiness.check", CapabilityVersion: "2",
			Input: request, Output: observation,
		}},
	}
	server := store.LogicalServer{ServerID: asked.ServerID, EnvironmentID: asked.EnvironmentID,
		InstanceRef: asked.InstanceRef, LifecycleState: protocolstate.ServerStarting}
	return operation, server
}

// vectorReadinessNow is one second after the observation was made.
func vectorReadinessNow(t *testing.T, observation json.RawMessage) time.Time {
	t.Helper()
	var observed readinessCheckOutput
	if err := json.Unmarshal(observation, &observed); err != nil {
		t.Fatal(err)
	}
	observedAt, err := time.Parse(time.RFC3339Nano, observed.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	return observedAt.Add(time.Second)
}

// vectorReadinessError returns the error the readiness assertion gives for
// observation as the answer to request, or "" when it permits ready.
func vectorReadinessError(t *testing.T, request, observation json.RawMessage) string {
	t.Helper()
	schemas := workflowTestSchemas(t)
	operation, server := vectorReadinessOperation(t, schemas.ProtocolVersion(), request, observation)
	_, err := buildReadinessAssertionAt(schemas, operation, server, startReadinessStep, vectorReadinessTTL, vectorReadinessNow(t, observation))
	return startStopR3ErrText(err)
}

// checkVectorVerdict requires got to be want, and the vector to permit ready
// exactly when there is no error.
func checkVectorVerdict(t *testing.T, got, want string, permitted bool) {
	t.Helper()
	if got != want {
		t.Fatalf("readiness error = %q; want %q", got, want)
	}
	if permitted != (got == "") {
		t.Fatalf("the vector permits ready = %v, but the readiness error is %q", permitted, got)
	}
}

func TestPublishedUnknownReadinessVectorBlocksReady(t *testing.T) {
	var vector struct {
		Input    json.RawMessage `json:"input"`
		Output   json.RawMessage `json:"output"`
		Expected struct {
			Permitted bool `json:"ready_transition_permitted"`
		} `json:"expected"`
	}
	loadPublishedResultVector(t, "game-readiness-unknown-blocks-ready.json", &vector)
	checkVectorVerdict(t, vectorReadinessError(t, vector.Input, vector.Output),
		`required readiness check "paper.players-joinable" did not pass at its declared version`, vector.Expected.Permitted)
}

func TestPublishedRequiredReadinessSetVector(t *testing.T) {
	var vector struct {
		Input       json.RawMessage `json:"input"`
		Evaluations []struct {
			CaseID string          `json:"case_id"`
			Output json.RawMessage `json:"output"`
		} `json:"evaluations"`
		Expected struct {
			Evaluations []struct {
				CaseID    string `json:"case_id"`
				Permitted bool   `json:"ready_transition_permitted"`
			} `json:"evaluations"`
		} `json:"expected"`
	}
	loadPublishedResultVector(t, "lifecycle-required-readiness-set.json", &vector)
	want := map[string]string{
		"all-required-checks-pass":  "",
		"required-check-missing":    vectorReadinessCount,
		"required-check-duplicated": `readiness observation contains unrequested check "paper.startup-complete"`,
		"wrong-check-version":       `required readiness check "paper.startup-complete" did not pass at its declared version`,
		"wrong-instance-target":     vectorReadinessUnbound,
		"unknown-result-enum":       vectorReadinessSchema,
	}
	if len(vector.Evaluations) != len(want) || len(vector.Expected.Evaluations) != len(want) {
		t.Fatalf("vector has %d cases and %d expectations; want %d", len(vector.Evaluations), len(vector.Expected.Evaluations), len(want))
	}
	for i, evaluation := range vector.Evaluations {
		t.Run(evaluation.CaseID, func(t *testing.T) {
			wanted, known := want[evaluation.CaseID]
			expected := vector.Expected.Evaluations[i]
			if !known || expected.CaseID != evaluation.CaseID {
				t.Fatalf("case %q is new or out of order (expectation %q)", evaluation.CaseID, expected.CaseID)
			}
			got := vectorReadinessError(t, vector.Input, evaluation.Output)
			if wanted == vectorReadinessSchema && strings.HasPrefix(got, wanted) {
				got = wanted // the rest is the schema library's own text
			}
			checkVectorVerdict(t, got, wanted, expected.Permitted)
		})
	}
}

type startBoundEvaluation struct {
	CaseID       string            `json:"case_id"`
	Capabilities map[string]string `json:"capability_versions"`
	DispatchedAt time.Time         `json:"readiness_dispatched_at"`
	Inspection   json.RawMessage   `json:"unit_inspection"`
	Observation  json.RawMessage   `json:"readiness_output"`
}

// operation is the start this case describes. The vector publishes no
// readiness request, so the request asks for exactly the checks it reports.
func (e startBoundEvaluation) operation(t *testing.T, version string) (store.OperationRecord, store.LogicalServer) {
	t.Helper()
	var observed readinessCheckOutput
	if err := json.Unmarshal(e.Observation, &observed); err != nil {
		t.Fatal(err)
	}
	request := readinessCheckInput{ServerID: observed.ServerID, EnvironmentID: observed.EnvironmentID, InstanceRef: observed.InstanceRef,
		GameReleaseID: observed.GameReleaseID, ReadinessCheckSetID: "game.paper:checks-v1"}
	for _, check := range observed.CheckResults {
		request.RequiredChecks = append(request.RequiredChecks, ReadinessRequirement{CheckID: check.CheckID, CheckVersion: check.CheckVersion})
	}
	operation, server := vectorReadinessOperation(t, version, mustMarshal(t, request), e.Observation)
	operation.Steps[0].StartedAt = &e.DispatchedAt
	operation.Steps[0].CapabilityVersion = e.Capabilities["game.readiness.check"]
	inspection := store.OperationStep{StepID: startVerifyRuntimeStep, StepType: "execution.unit.inspect", Status: protocolstate.StepSucceeded,
		AdapterID: "execution.systemd", CapabilityName: "execution.unit.inspect",
		CapabilityVersion: e.Capabilities["execution.unit.inspect"], Output: e.Inspection}
	operation.Steps = append([]store.OperationStep{inspection}, operation.Steps...)
	return operation, server
}

// startBoundReadinessError applies the checks of a start in their order: the
// capability versions, which are checked before the unit start is dispatched,
// and then those of startReadinessAssertion. The one difference is the clock,
// which reads ten seconds after the vector's dispatch.
func startBoundReadinessError(t *testing.T, evaluation startBoundEvaluation) (dispatchErr, readyErr string) {
	t.Helper()
	schemas := workflowTestSchemas(t)
	operation, server := evaluation.operation(t, schemas.ProtocolVersion())
	if err := checkRuntimeIdentityCapabilities(operation.Steps); err != nil {
		return err.Error(), err.Error()
	}
	now := evaluation.DispatchedAt.Add(10 * time.Second)
	if _, err := buildReadinessAssertionAt(schemas, operation, server, startReadinessStep, vectorReadinessTTL, now); err != nil {
		return "", err.Error()
	}
	start, err := startReadiness.startedRuntime(operation)
	if err != nil {
		return "", err.Error()
	}
	return "", startStopR3ErrText(checkReadinessFollowsStart(evaluation.Observation, start))
}

func TestPublishedStartBoundReadinessVector(t *testing.T) {
	var vector struct {
		Evaluations []startBoundEvaluation `json:"evaluations"`
		Expected    struct {
			Evaluations []struct {
				CaseID   string `json:"case_id"`
				Dispatch bool   `json:"start_dispatch_permitted"`
				Ready    bool   `json:"ready_transition_permitted"`
			} `json:"evaluations"`
		} `json:"expected"`
	}
	loadPublishedResultVector(t, "game-readiness-start-bound-evidence.json", &vector)
	want := map[string]string{
		"fresh-same-runtime":              "",
		"observed-at-skew-allowance":      "",
		"aggregate-beyond-skew-allowance": "readiness observation predates its dispatch by more than the 30s clock-skew allowance",
		"check-beyond-skew-allowance":     `readiness check "paper.startup-complete" observation predates its dispatch by more than the 30s clock-skew allowance`,
		"other-runtime":                   "readiness observation runtime_id does not match the started runtime",
		"readiness-without-runtime":       "readiness observation did not report a runtime_id",
		"inspection-without-runtime":      "unit inspection after start did not report a runtime_id",
		"readiness-capability-version-1":  startReadinessVersionError,
		"inspect-capability-version-1":    startInspectVersionError,
	}
	if len(vector.Evaluations) != len(want) || len(vector.Expected.Evaluations) != len(want) {
		t.Fatalf("vector has %d cases and %d expectations; want %d", len(vector.Evaluations), len(vector.Expected.Evaluations), len(want))
	}
	for i, evaluation := range vector.Evaluations {
		t.Run(evaluation.CaseID, func(t *testing.T) {
			wanted, known := want[evaluation.CaseID]
			expected := vector.Expected.Evaluations[i]
			if !known || expected.CaseID != evaluation.CaseID {
				t.Fatalf("case %q is new or out of order (expectation %q)", evaluation.CaseID, expected.CaseID)
			}
			dispatchErr, readyErr := startBoundReadinessError(t, evaluation)
			if expected.Dispatch != (dispatchErr == "") {
				t.Fatalf("the vector permits the start = %v, but the dispatch error is %q", expected.Dispatch, dispatchErr)
			}
			checkVectorVerdict(t, readyErr, wanted, expected.Ready)
		})
	}
}
