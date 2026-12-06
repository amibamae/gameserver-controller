package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

const (
	referenceSaveTarget = `{"server_id":"server-1","environment_id":"staging","instance_ref":` + testExternalRef + `}`
	referenceSaveRef    = `{"adapter_id":"game.paper","environment_id":"staging","resource_kind":"save","external_id":"save-1"}`
	referenceOtherRef   = `{"adapter_id":"game.paper","environment_id":"staging","resource_kind":"save","external_id":"save-other"}`
)

// unknownSaveOutput is a schema-valid game.save.request output whose outcome
// is unknown and that names ref for reconciliation.
func unknownSaveOutput(ref string) json.RawMessage {
	return json.RawMessage(`{"target":` + referenceSaveTarget + `,"release_id":"paper-test-1","outcome":"outcome_unknown","observed_at":"2026-12-03T10:00:00Z","reconciliation_ref":` + ref + `}`)
}

func unknownResponse(output, envelopeRef string) adapter.InvokeResponse {
	response := adapter.InvokeResponse{JSONRPC: "2.0", ID: "request-1", Result: adapter.InvokeResult{
		Outcome: adapter.OutcomeUnknown, Output: json.RawMessage(output), ObservedAt: time.Now().UTC()}}
	if envelopeRef != "" {
		response.Result.ExternalOperationRef = json.RawMessage(envelopeRef)
	}
	return response
}

func TestNormalizeUnknownReference(t *testing.T) {
	saveOutput := string(unknownSaveOutput(referenceSaveRef))
	unitOutput := `{"external_operation_ref":` + referenceSaveRef + `,"reconciliation_ref":` + referenceOtherRef + `}`
	completed := unknownResponse(saveOutput, referenceOtherRef)
	completed.Result.Outcome = adapter.OutcomeCompleted
	for _, tc := range []struct {
		name       string
		response   adapter.InvokeResponse
		consistent bool
		want       string
	}{
		{name: "capability reference only", response: unknownResponse(saveOutput, ""), consistent: true, want: referenceSaveRef},
		{name: "matching envelope reference", response: unknownResponse(saveOutput, referenceSaveRef), consistent: true, want: referenceSaveRef},
		{name: "envelope reference only", response: unknownResponse(testExternalRef, referenceSaveRef), consistent: true, want: referenceSaveRef},
		{name: "no reference", response: unknownResponse(testExternalRef, ""), consistent: true, want: ""},
		{name: "output is not an object", response: unknownResponse(`"text"`, referenceSaveRef), consistent: true, want: referenceSaveRef},
		{name: "conflicting envelope reference", response: unknownResponse(saveOutput, referenceOtherRef), consistent: false, want: referenceOtherRef},
		{name: "conflicting capability references", response: unknownResponse(unitOutput, ""), consistent: false, want: ""},
		{name: "completed outcome is unchanged", response: completed, consistent: true, want: referenceOtherRef},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, consistent := normalizeUnknownReference(tc.response)
			if consistent != tc.consistent {
				t.Fatalf("consistent = %v, want %v", consistent, tc.consistent)
			}
			if string(got.Result.ExternalOperationRef) != tc.want {
				t.Fatalf("reference = %s, want %s", got.Result.ExternalOperationRef, tc.want)
			}
		})
	}
}

// TestNormalizeUnknownReferenceMatchesPublishedVector runs the reference
// cases of operations.unknown-result-reference-projection. The schema cases
// of that vector are covered by responseMalformed.
func TestNormalizeUnknownReferenceMatchesPublishedVector(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "operation-unknown-result-reference-projection.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Input struct {
			Response    adapter.InvokeResponse `json:"base_adapter_response"`
			Evaluations []struct {
				CaseID    string `json:"case_id"`
				Overrides struct {
					Result struct {
						ExternalOperationRef json.RawMessage `json:"external_operation_ref"`
					} `json:"result"`
				} `json:"adapter_response_overrides"`
			} `json:"evaluations"`
		} `json:"input"`
		Expected struct {
			Cases map[string]struct {
				Consistent *bool `json:"references_consistent"`
				Normalized bool  `json:"reference_normalized"`
			} `json:"cases"`
		} `json:"expected"`
	}
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	var capability capabilityReferences
	if err := json.Unmarshal(vector.Input.Response.Result.Output, &capability); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, evaluation := range vector.Input.Evaluations {
		want := vector.Expected.Cases[evaluation.CaseID]
		if want.Consistent == nil || (!want.Normalized && *want.Consistent) {
			continue // a schema case: the response never reaches normalization.
		}
		response := vector.Input.Response
		response.Result.ExternalOperationRef = evaluation.Overrides.Result.ExternalOperationRef
		got, consistent := normalizeUnknownReference(response)
		if consistent != *want.Consistent {
			t.Fatalf("%s: consistent = %v, want %v", evaluation.CaseID, consistent, *want.Consistent)
		}
		if normalized := consistent && equalJSON(got.Result.ExternalOperationRef, capability.ReconciliationRef); normalized != want.Normalized {
			t.Fatalf("%s: normalized = %v, want %v", evaluation.CaseID, normalized, want.Normalized)
		}
		checked++
	}
	if checked != 3 {
		t.Fatalf("checked %d reference cases, want 3", checked)
	}
}

// saveRequestAdapters answers every call with one scripted response and
// reports the test capability with the game.save.request output schema.
type saveRequestAdapters struct {
	adapterRuntime
	response adapter.InvokeResponse
}

func (a saveRequestAdapters) Descriptor(adapterID string) (adapter.Descriptor, error) {
	descriptor, err := a.adapterRuntime.Descriptor(adapterID)
	if err != nil {
		return descriptor, err
	}
	descriptor.Capabilities = append([]adapter.Capability(nil), descriptor.Capabilities...)
	descriptor.Capabilities[0].OutputSchemaURI = "urn:gameserver-controller:" + a.ProtocolVersion() + ":game:save-request-output"
	return descriptor, nil
}

func (a saveRequestAdapters) Invoke(_ context.Context, _ string, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	response := a.response
	response.ID = request.ID
	return response, nil
}

func TestEngineRecordsTheCapabilityReconciliationReference(t *testing.T) {
	for _, tc := range []struct {
		name, envelopeRef, wantRef, wantStatus, wantError string
	}{
		{name: "capability reference", wantRef: referenceSaveRef, wantStatus: "needs_operator", wantError: "core.reconciliation.operator_required"},
		{name: "matching envelope reference", envelopeRef: referenceSaveRef, wantRef: referenceSaveRef, wantStatus: "needs_operator", wantError: "core.reconciliation.operator_required"},
		{name: "conflicting envelope reference", envelopeRef: referenceOtherRef, wantStatus: "needs_operator", wantError: "core.adapter.reference_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newEngineFixture(t, "save-reference", "1", []fakeadapter.Reply{})
			fixture.engine.adapters = saveRequestAdapters{fixture.engine.adapters, unknownResponse(string(unknownSaveOutput(referenceSaveRef)), tc.envelopeRef)}
			stored, err := fixture.engine.Run(context.Background(), fixture.operation.Record.OperationID)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			step := stored.Record.Steps[0]
			if string(stored.Record.Status) != tc.wantStatus || errorCode(stored.Record.Error) != tc.wantError {
				t.Fatalf("operation %s with %s, want %s with %s", stored.Record.Status, errorCode(stored.Record.Error), tc.wantStatus, tc.wantError)
			}
			if step.Status != protocolstate.StepOutcomeUnknown || len(step.Output) != 0 {
				t.Fatalf("step %s with output %s, want outcome_unknown without output", step.Status, step.Output)
			}
			if string(step.ExternalOperationRef) != tc.wantRef {
				t.Fatalf("step reference = %s, want %s", step.ExternalOperationRef, tc.wantRef)
			}
		})
	}
}
