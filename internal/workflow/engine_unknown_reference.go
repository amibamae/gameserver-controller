package workflow

import (
	"encoding/json"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// capabilityReferences are the reconciliation references a capability output
// may carry (protocol/operations.md section 16): game.save.request,
// game.backup.prepare and game.migrate name reconciliation_ref, and the
// systemd unit outputs name external_operation_ref.
type capabilityReferences struct {
	ReconciliationRef    json.RawMessage `json:"reconciliation_ref"`
	ExternalOperationRef json.RawMessage `json:"external_operation_ref"`
}

// normalizeUnknownReference copies the capability-level reference of an
// unknown outcome into the envelope's external operation reference, which
// is what the step records. It reports false when the envelope and the
// capability output name different references; the result is then untrusted.
// Other outcomes are returned unchanged.
func normalizeUnknownReference(response adapter.InvokeResponse) (adapter.InvokeResponse, bool) {
	if response.Result.Outcome != adapter.OutcomeUnknown {
		return response, true
	}
	var references capabilityReferences
	if json.Unmarshal(response.Result.Output, &references) != nil {
		// An output that is not a JSON object names no capability reference,
		// so only the envelope reference applies.
		return response, true
	}
	normalized := response.Result.ExternalOperationRef
	for _, reference := range []json.RawMessage{references.ReconciliationRef, references.ExternalOperationRef} {
		if len(reference) == 0 {
			continue
		}
		if len(normalized) > 0 && !equalJSON(normalized, reference) {
			return response, false
		}
		normalized = reference
	}
	response.Result.ExternalOperationRef = append(json.RawMessage(nil), normalized...)
	return response, true
}
