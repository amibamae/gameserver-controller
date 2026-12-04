package adapterprocess

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// negotiationVector is the part of the published protocol-version negotiation
// vector that the adapter side of the handshake answers.
type negotiationVector struct {
	Cases []struct {
		CaseID          string   `json:"case_id"`
		LocalVersions   []string `json:"local_protocol_versions"`
		PeerVersions    []string `json:"peer_protocol_versions"`
		FailedVersion   string   `json:"version_that_failed_validation_or_authorization"`
		SelectedVersion string   `json:"selected_protocol_version"`
	} `json:"cases"`
	Expected struct {
		Cases []struct {
			CaseID         string  `json:"case_id"`
			Accepted       bool    `json:"accepted"`
			ErrorCode      *string `json:"error_code"`
			SessionCreated bool    `json:"session_created"`
		} `json:"cases"`
	} `json:"expected"`
}

func loadNegotiationVector(t *testing.T) negotiationVector {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "protocol-version-negotiation-no-downgrade.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector negotiationVector
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	if len(vector.Cases) != len(vector.Expected.Cases) {
		t.Fatalf("vector has %d cases and %d expectations", len(vector.Cases), len(vector.Expected.Cases))
	}
	return vector
}

// TestServeHandshakeMatchesPublishedNegotiationVector runs the adapter side of
// adapter.initialize against the published negotiation cases. The
// no-downgrade case is a controller rule (the controller offers one version),
// so it is skipped here.
func TestServeHandshakeMatchesPublishedNegotiationVector(t *testing.T) {
	vector := loadNegotiationVector(t)
	checked := 0
	for i, input := range vector.Cases {
		want := vector.Expected.Cases[i]
		if input.CaseID != want.CaseID {
			t.Fatalf("case %d: input %q, expectation %q", i, input.CaseID, want.CaseID)
		}
		if input.FailedVersion != "" {
			continue
		}
		t.Run(input.CaseID, func(t *testing.T) {
			if len(input.LocalVersions) != 1 {
				t.Fatalf("adapter fake supports one version, case lists %v", input.LocalVersions)
			}
			offered, err := json.Marshal(input.PeerVersions)
			if err != nil {
				t.Fatal(err)
			}
			line := `{"jsonrpc":"2.0","id":"init","method":"adapter.initialize","params":{"protocol_versions":` + string(offered) +
				`,"controller":{"implementation_id":"test","implementation_version":"1"}}}`
			responses := serveLines(t, scriptedFake(t, input.LocalVersions[0], 0), line)
			if len(responses) != 1 {
				t.Fatalf("got %d responses, want 1", len(responses))
			}
			assertHandshakeOutcome(t, responses[0], want.Accepted, want.ErrorCode, input.SelectedVersion)
		})
		checked++
	}
	if checked != 2 {
		t.Fatalf("checked %d negotiation cases, want 2", checked)
	}
}

func assertHandshakeOutcome(t *testing.T, response envelope, accepted bool, errorCode *string, selected string) {
	t.Helper()
	if accepted {
		var result struct {
			Selected  string `json:"selected_protocol_version"`
			SessionID string `json:"session_id"`
		}
		if response.Error != nil || json.Unmarshal(response.Result, &result) != nil {
			t.Fatalf("handshake refused: %+v", response)
		}
		if result.Selected != selected || result.SessionID == "" {
			t.Fatalf("selected %q with session %q, want %q and a session", result.Selected, result.SessionID, selected)
		}
		return
	}
	if response.Error == nil || len(response.Result) != 0 {
		t.Fatalf("handshake was not refused: %+v", response)
	}
	var problem struct {
		Code     string `json:"code"`
		Category string `json:"category"`
		Message  string `json:"message"`
	}
	if err := json.Unmarshal(response.Error.Data, &problem); err != nil {
		t.Fatal(err)
	}
	if errorCode == nil {
		t.Fatal("vector refuses the handshake without an error code")
	}
	if problem.Code != *errorCode {
		t.Fatalf("error code %q, want %q", problem.Code, *errorCode)
	}
	if problem.Category != "compatibility_failure" || problem.Message != "no mutually supported protocol version" {
		t.Fatalf("problem %+v", problem)
	}
	if response.Error.Message != "no mutually supported protocol version" {
		t.Fatalf("error message %q", response.Error.Message)
	}
}
