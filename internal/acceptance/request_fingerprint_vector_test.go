package acceptance

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

// TestRequestFingerprintMatchesPublishedVector reproduces every case of the
// published request-fingerprint-jcs vector: accepted cases yield the exact
// fingerprint, rejected cases yield no fingerprint.
func TestRequestFingerprintMatchesPublishedVector(t *testing.T) {
	var vector struct {
		Input struct {
			Cases []struct {
				CaseID         string `json:"case_id"`
				ParametersJSON string `json:"parameters_json"`
			} `json:"cases"`
		} `json:"input"`
		Expected struct {
			Cases map[string]struct {
				Accepted    bool   `json:"accepted"`
				Fingerprint string `json:"fingerprint"`
			} `json:"cases"`
		} `json:"expected"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "request-fingerprint-jcs.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	if len(vector.Input.Cases) == 0 || len(vector.Input.Cases) != len(vector.Expected.Cases) {
		t.Fatalf("vector has %d inputs and %d expectations", len(vector.Input.Cases), len(vector.Expected.Cases))
	}
	for _, input := range vector.Input.Cases {
		t.Run(input.CaseID, func(t *testing.T) {
			want, ok := vector.Expected.Cases[input.CaseID]
			if !ok {
				t.Fatalf("no expectation for %s", input.CaseID)
			}
			got, err := RequestFingerprint(json.RawMessage(input.ParametersJSON))
			if (err == nil) != want.Accepted {
				t.Fatalf("accepted = %v, want %v (error: %v)", err == nil, want.Accepted, err)
			}
			if got != want.Fingerprint {
				t.Fatalf("fingerprint = %q, want %q", got, want.Fingerprint)
			}
		})
	}
}

// TestRequestFingerprintRejectionMessages pins the two refusal messages.
func TestRequestFingerprintRejectionMessages(t *testing.T) {
	_, err := RequestFingerprint(json.RawMessage(`{"count":9007199254740992}`))
	want := "request parameters are not valid protocol JSON: invalid JSON text: integer 9007199254740992 exceeds the interoperable safe-integer range"
	if err == nil || err.Error() != want || !errors.Is(err, schemaregistry.ErrInvalidJSONText) {
		t.Fatalf("unsafe integer error = %v, want %q wrapping ErrInvalidJSONText", err, want)
	}
	for _, parameters := range []string{`[1,2]`, `null`, `"plan"`} {
		_, err := RequestFingerprint(json.RawMessage(parameters))
		if err == nil || err.Error() != "request parameters must be a JSON object" {
			t.Fatalf("RequestFingerprint(%s) = %v, want the object refusal", parameters, err)
		}
	}
}
