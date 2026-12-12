package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/stagingobserver"
	"github.com/amibamae/gameserver-controller/internal/stagingpaper"
)

const (
	testMachineID      = "1234567890abcdef1234567890abcdef"
	testArtifactSHA256 = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
)

func TestRunPaperObserverReportsVerifiedFile(t *testing.T) {
	profile, path, machine := paperFixture(t)
	input := paperFixtureRPC(t, profile.Target)
	var stdout, stderr bytes.Buffer
	streams := commandIO{input: strings.NewReader(input), output: &stdout, diagnostics: &stderr}
	if err := run(t.Context(), []string{"--profile", path, "--component", "paper"}, streams, machine); err != nil {
		t.Fatal(err)
	}
	if stderr.Len() != 0 || strings.Contains(stdout.String(), testMachineID) {
		t.Fatal("unexpected diagnostics or machine identity disclosure")
	}
	checkPaperRPCOutput(t, &stdout, profile.Target.GameAdapterID)
}

func checkPaperRPCOutput(t *testing.T, output *bytes.Buffer, adapterID string) {
	t.Helper()
	decoder := json.NewDecoder(output)
	result := decodeFixtureResult(t, decoder, "init")
	if !bytes.Contains(result, []byte(`"selected_protocol_version":"1.0.0"`)) {
		t.Fatalf("staging adapter rejected Protocol 1.0.0: %s", result)
	}
	result = decodeFixtureResult(t, decoder, "describe")
	var descriptor adapter.Descriptor
	if err := json.Unmarshal(result, &descriptor); err != nil {
		t.Fatal(err)
	}
	if descriptor.AdapterID != adapterID || len(descriptor.Capabilities) != 1 {
		t.Fatalf("unexpected staging observer descriptor: %s", result)
	}
	if capability := descriptor.Capabilities[0]; capability.Name != "game.validate_installation" || capability.Mutating {
		t.Fatalf("unexpected staging observer capability: %+v", capability)
	}
	checkPaperArtifactReply(t, decodeFixtureResult(t, decoder, "read"))
}

func checkPaperArtifactReply(t *testing.T, result json.RawMessage) {
	t.Helper()
	var observation struct {
		Output  json.RawMessage `json:"output"`
		Outcome adapter.Outcome `json:"outcome"`
	}
	if err := json.Unmarshal(result, &observation); err != nil {
		t.Fatal(err)
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := schemas.ValidateJSON("urn:gameserver-controller:1.0.0:game:validate-installation-output", observation.Output); err != nil {
		t.Fatal(err)
	}
	if observation.Outcome != adapter.OutcomeCompleted || bytes.Count(observation.Output, []byte(testArtifactSHA256)) != 2 {
		t.Fatalf("observer did not report expected and measured hashes: %s", result)
	}
}

func decodeFixtureResult(t *testing.T, decoder *json.Decoder, wantID string) json.RawMessage {
	t.Helper()
	var response struct {
		ID     string          `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := decoder.Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.ID != wantID || len(response.Result) == 0 || len(response.Error) != 0 {
		t.Fatalf("unexpected response for %s: %+v", wantID, response)
	}
	return response.Result
}

func TestRunRefusesWrongGuestBeforeServing(t *testing.T) {
	profile, path, machine := paperFixture(t)
	writeObserverFixture(t, machine, strings.Repeat("e", 32)+"\n")
	var stdout bytes.Buffer
	streams := commandIO{input: strings.NewReader(paperFixtureRPC(t, profile.Target)), output: &stdout, diagnostics: &stdout}
	err := run(t.Context(), []string{"--component", "paper", "--profile", path}, streams, machine)
	if err == nil || err.Error() != "staging observer profile does not match the guest machine ID" || stdout.Len() != 0 {
		t.Fatalf("wrong guest returned %v and %q", err, stdout.String())
	}
}

func TestLoadProfileRefusesUnsafeInputs(t *testing.T) {
	for _, tc := range []struct{ profile, want string }{
		{`{"schema_version":1,"classification":"production","machine_id":"` + testMachineID + `"}`, "staging observer requires a version 1 staging profile"},
		{`{"schema_version":2,"classification":"staging"}`, "staging observer requires a version 1 staging profile"},
		{`{"schema_version":1,"classification":"staging","machine_id":"` + strings.Repeat("0", 32) + `"}`, "staging observer profile requires a valid guest machine ID"},
		{`{"schema_version":1,"classification":"staging","classification":"staging"}`, "staging observer profile must be strict JSON with known fields"},
		{`{"schema_version":1,"classification":"staging","endpoint":"https://example.invalid"}`, "staging observer profile must be strict JSON with known fields"},
		{`{"schema_version":1,"classification":"staging","Classification":"production"}`, "staging observer profile must be strict JSON with known fields"},
		{`{"schema_version":1,"classification":"staging","paper":{"artifacts":[{"\u017fha256":"unexpected"}]}}`, "staging observer profile must be strict JSON with known fields"},
		{strings.Repeat(" ", maxProfileSize+1), "could not read a bounded regular staging observer profile"},
	} {
		path := filepath.Join(t.TempDir(), "observer.json")
		writeObserverFixture(t, path, tc.profile)
		if _, err := loadProfile(path); err == nil || err.Error() != tc.want {
			t.Errorf("loadProfile = %v, want %q", err, tc.want)
		}
	}
}

func paperFixture(t *testing.T) (observerProfile, string, string) {
	t.Helper()
	root := t.TempDir()
	profile := observerProfile{SchemaVersion: 1, Classification: "staging", MachineID: testMachineID,
		Target: stagingobserver.Pins{
			ServerID: "stage-paper", EnvironmentID: "staging", HostingAdapterID: "hosting.proxmox",
			InstanceID: "stage-node/101", UnitID: "paper-stage.service", ReleaseID: "paper-stage-1",
			ExecutionAdapterID: "execution.systemd-staging", GameAdapterID: "game.paper-staging",
		},
		Paper: stagingpaper.Config{Root: root, Artifacts: []stagingpaper.Artifact{
			{ID: "server-jar", Path: "paper.jar", SHA256: testArtifactSHA256},
		}},
	}
	writeObserverFixture(t, filepath.Join(root, "paper.jar"), "abc")
	path, machine := filepath.Join(t.TempDir(), "observer.json"), filepath.Join(t.TempDir(), "machine-id")
	writeObserverFixture(t, path, string(fixtureJSON(t, profile)))
	writeObserverFixture(t, machine, testMachineID+"\n")
	return profile, path, machine
}

func paperFixtureRPC(t *testing.T, pins stagingobserver.Pins) string {
	t.Helper()
	params := map[string]any{"release_id": pins.ReleaseID, "target": map[string]any{
		"server_id": pins.ServerID, "environment_id": pins.EnvironmentID, "instance_ref": map[string]any{
			"adapter_id": pins.HostingAdapterID, "environment_id": pins.EnvironmentID,
			"resource_kind": "instance", "external_id": pins.InstanceID,
		},
	}}
	request := adapter.InvokeRequest{JSONRPC: "2.0", ID: "read", Method: "adapter.invoke", Params: adapter.InvokeParams{
		Capability: "game.validate_installation", ProtocolVersion: "1.0.0", Input: fixtureJSON(t, params),
		RequestContext: adapter.RequestContext{RequestID: "read", CorrelationID: "test", Deadline: time.Now().UTC().Add(time.Minute),
			ServerID: pins.ServerID, EnvironmentID: pins.EnvironmentID},
	}}
	return `{"jsonrpc":"2.0","id":"init","method":"adapter.initialize","params":{"protocol_versions":["1.0.0"],"controller":{"implementation_id":"fixture","implementation_version":"1"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":"describe","method":"adapter.describe","params":{}}` + "\n" +
		string(fixtureJSON(t, request)) + "\n"
}

func fixtureJSON(t *testing.T, document any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func writeObserverFixture(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
