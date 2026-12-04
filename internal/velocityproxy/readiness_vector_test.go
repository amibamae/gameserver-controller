package velocityproxy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// readinessTransferVector is the part of a published readiness-before-transfer
// fixture that the adapter's readiness check consumes.
type readinessTransferVector struct {
	Input struct {
		TransferRequest struct {
			ServerID            string             `json:"server_id"`
			EnvironmentID       string             `json:"environment_id"`
			ExpectedInstanceRef ResourceRef        `json:"expected_instance_ref"`
			ReadinessAssertion  ReadinessAssertion `json:"readiness_assertion"`
		} `json:"transfer_request"`
		ValidationTime time.Time `json:"validation_time"`
	} `json:"input"`
	Expected struct {
		ErrorCode *string `json:"error_code"`
	} `json:"expected"`
}

// TestReadinessProblemMatchesPublishedTransferVectors pins the adapter's
// readiness reason codes to the published conformance vectors, so the codes a
// client sees from the adapter are the ones the protocol package publishes.
func TestReadinessProblemMatchesPublishedTransferVectors(t *testing.T) {
	for _, name := range []string{
		"readiness-required-before-transfer",
		"readiness-target-mismatch-before-transfer",
		"readiness-server-mismatch-before-transfer",
		"readiness-not-yet-valid-before-transfer",
		"readiness-invalid-window-before-transfer",
	} {
		t.Run(name, func(t *testing.T) {
			vector := readReadinessTransferVector(t, name)
			request := vector.Input.TransferRequest
			validationTime := vector.Input.ValidationTime
			adapter := &Adapter{now: func() time.Time { return validationTime }}
			got := adapter.readinessProblem(request.ReadinessAssertion, request.ServerID, request.EnvironmentID, request.ExpectedInstanceRef)
			want := ""
			if vector.Expected.ErrorCode != nil {
				want = *vector.Expected.ErrorCode
			}
			if got != want {
				t.Fatalf("readinessProblem = %q, want %q", got, want)
			}
		})
	}
}

func readReadinessTransferVector(t *testing.T, name string) readinessTransferVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", name+".json"))
	if err != nil {
		t.Fatalf("read vector %s: %v", name, err)
	}
	var vector readinessTransferVector
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatalf("decode vector %s: %v", name, err)
	}
	return vector
}
