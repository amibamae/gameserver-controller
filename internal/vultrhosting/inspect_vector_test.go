package vultrhosting

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/vultrapi"
)

// Requirement (protocol/conformance/requirements.md, Hosting): inspect
// returns the exact provider instance, and an unknown state is never active.
// Vectors: hosting-instance-inspect-exact-active.json,
// hosting-instance-inspect-target-mismatch.json and
// hosting-instance-inspect-unknown-not-active.json.
//
// Each vector's input runs through the schema-validating registry against the
// real Vultr adapter, with a fake Vultr API that returns the instance the
// published output describes. The vectors name the adapter hosting.example;
// the test uses its own adapter ID in the same place. Fields the adapter fills
// from its own clock or wording (observed_at, safe_diagnostics) and the
// optional os block, which the Vultr adapter does not report, are left out of
// the comparison. Only GetInstance is called, so inspection is read-only.

type hostingInspectVector struct {
	Input struct {
		HostingInput  json.RawMessage `json:"hosting_input"`
		HostingOutput map[string]any  `json:"hosting_output"`
	} `json:"input"`
}

func loadHostingInspectVector(t *testing.T, name string) (string, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", name))
	if err != nil {
		t.Fatal(err)
	}
	var vector hostingInspectVector
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	input := strings.ReplaceAll(string(vector.Input.HostingInput), `"hosting.example"`, `"`+testAdapterID+`"`)
	vector.Input.HostingOutput["instance_ref"].(map[string]any)["adapter_id"] = testAdapterID
	return input, vector.Input.HostingOutput
}

// comparableInspectFields drops the fields the adapter fills itself or does
// not report.
func comparableInspectFields(output map[string]any) map[string]any {
	kept := make(map[string]any, len(output))
	for key, value := range output {
		switch key {
		case "observed_at", "safe_diagnostics", "os":
		default:
			kept[key] = value
		}
	}
	return kept
}

func TestHostingInspectVectorExactActive(t *testing.T) {
	input, published := loadHostingInspectVector(t, "hosting-instance-inspect-exact-active.json")
	reader := &fakeReader{instance: vultrapi.Instance{ID: "instance-012", Region: "region-sfo", Plan: "compute-small", Status: "active", PowerStatus: "running", ServerStatus: "ok"}}
	output, err := invoke(t, testRegistry(t, reader, fakeCredentials{}), capabilityInspect, input)
	if err != nil {
		t.Fatal(err)
	}
	requireSameInspectFields(t, output, published)
	if reader.calls != 1 {
		t.Fatalf("provider calls = %d, want one read", reader.calls)
	}
}

// TestHostingInspectVectorTargetMismatch has the provider answer with another
// instance. The adapter refuses the answer rather than reporting that
// instance, so it is never treated as the requested one.
func TestHostingInspectVectorTargetMismatch(t *testing.T) {
	input, published := loadHostingInspectVector(t, "hosting-instance-inspect-target-mismatch.json")
	other := published["instance_ref"].(map[string]any)["external_id"].(string)
	reader := &fakeReader{instance: vultrapi.Instance{ID: other, Region: "region-sfo", Plan: "compute-small", Status: "active", PowerStatus: "running", ServerStatus: "ok"}}
	_, err := invoke(t, testRegistry(t, reader, fakeCredentials{}), capabilityInspect, input)
	const want = "Vultr returned a different instance than the one requested"
	if errorText(err) != want {
		t.Fatalf("err = %s, want %q", errorText(err), want)
	}
}

// TestHostingInspectVectorUnknownNotActive has the provider report a running
// instance whose server status it does not identify. The result is unknown,
// never active.
func TestHostingInspectVectorUnknownNotActive(t *testing.T) {
	input, published := loadHostingInspectVector(t, "hosting-instance-inspect-unknown-not-active.json")
	reader := &fakeReader{instance: vultrapi.Instance{ID: "instance-012", Status: "active", PowerStatus: "running"}}
	output, err := invoke(t, testRegistry(t, reader, fakeCredentials{}), capabilityInspect, input)
	if err != nil {
		t.Fatal(err)
	}
	requireSameInspectFields(t, output, published)
}

func requireSameInspectFields(t *testing.T, output, published map[string]any) {
	t.Helper()
	got, want := comparableInspectFields(output), comparableInspectFields(published)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("output = %v, want the published %v", got, want)
	}
}
