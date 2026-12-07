package adapterprocess

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"slices"
	"testing"
	"time"
)

type recordedNegotiationInput struct{ bytes.Buffer }

func (*recordedNegotiationInput) Close() error { return nil }

func TestControllerDoesNotDowngradeAfterNegotiationValidationFailure(t *testing.T) {
	vector := loadNegotiationVector(t)
	for index, input := range vector.Cases {
		if input.FailedVersion == "" {
			continue
		}
		want := vector.Expected.Cases[index]
		if want.CaseID != input.CaseID || want.Accepted || want.SessionCreated {
			t.Fatalf("case %q must refuse the lower version without a session", input.CaseID)
		}
		assertControllerRefusesNegotiatedDowngrade(t, input.FailedVersion, input.SelectedVersion)
		return
	}
	t.Fatal("published negotiation vector has no downgrade case")
}

func assertControllerRefusesNegotiatedDowngrade(t *testing.T, supported, rejected string) {
	t.Helper()
	frame, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": "gsc-1",
		"result": map[string]string{"selected_protocol_version": rejected, "session_id": "unused-session"},
	})
	if err != nil {
		t.Fatal(err)
	}
	input := new(recordedNegotiationInput)
	frames := make(chan frameResult, 1)
	frames <- frameResult{frame: frame}
	close(frames)
	connection := &Process{schemas: loadSchemas(t), cmd: &exec.Cmd{}, stdin: input, frames: frames, closed: make(chan struct{})}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err = connection.handshake(ctx, Config{ControllerID: "test.controller", ControllerVersion: "1"})
	if err == nil || err.Error() != "adapter selected a protocol version the controller did not offer" {
		t.Fatalf("controller handshake = %v, want refusal of the unoffered version", err)
	}
	var request struct {
		Method string `json:"method"`
		Params struct {
			Versions []string `json:"protocol_versions"`
		} `json:"params"`
	}
	decoder := json.NewDecoder(input)
	if err := decoder.Decode(&request); err != nil {
		t.Fatal(err)
	}
	if request.Method != "adapter.initialize" || !slices.Equal(request.Params.Versions, []string{supported}) {
		t.Fatalf("controller offered %v in %q, want only %q", request.Params.Versions, request.Method, supported)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		t.Fatal("controller made another protocol call after refusing the lower version")
	}
}
