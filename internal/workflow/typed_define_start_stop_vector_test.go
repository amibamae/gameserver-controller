package workflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// Requirement (protocol/conformance/requirements.md, Operations): typed
// success results bind to the durable target, start proves readiness for that
// start, and stop records save and termination. Vectors:
// typed-define-start-stop-results.json, -no-drain.json and
// -no-proxy-drain.json.
//
// The published define, start and stop operations of each valid vector run
// through the controller's own terminal result checks: the engine's success
// result guard (validOperationResult) for define, and hasValidStartResult and
// hasValidStopResult, which gate the lifecycle projection. Each must accept the
// published result, and each must refuse it once it names another server or
// instance.
//
// Not tested here: typed-define-start-stop-target-mismatch.json and
// -future-readiness.json. These checks accept both today (the define guard
// does not compare operation_data with the durable target, and the start
// check has no time input). Both are mitigated upstream (the define result is
// built from the operation target; readiness aggregation refuses a
// future-dated assertion) and are recorded for the lifecycle owner.

type typedDefineStartStopVector struct {
	Input struct {
		Define store.OperationRecord `json:"define_operation"`
		Start  store.OperationRecord `json:"start_operation"`
		Stop   store.OperationRecord `json:"stop_operation"`
	} `json:"input"`
}

func loadTypedDefineStartStopVector(t *testing.T, name string) typedDefineStartStopVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", name))
	if err != nil {
		t.Fatal(err)
	}
	var vector typedDefineStartStopVector
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	return vector
}

// resultInstance returns the instance a lifecycle result reports, which is
// the logical server's current instance in these vectors.
func resultInstance(t *testing.T, result json.RawMessage) json.RawMessage {
	t.Helper()
	var document struct {
		OperationData struct {
			InstanceRef json.RawMessage `json:"instance_ref"`
		} `json:"operation_data"`
	}
	if err := json.Unmarshal(result, &document); err != nil || len(document.OperationData.InstanceRef) == 0 {
		t.Fatalf("result has no instance_ref: %v", err)
	}
	return document.OperationData.InstanceRef
}

func TestPublishedDefineStartStopResultsPassTheTerminalChecks(t *testing.T) {
	schemas, err := loadWorkflowTestSchemas()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"typed-define-start-stop-results.json", "typed-define-start-stop-no-drain.json", "typed-define-start-stop-no-proxy-drain.json"} {
		t.Run(name, func(t *testing.T) {
			vector := loadTypedDefineStartStopVector(t, name)
			define, start, stop := vector.Input.Define, vector.Input.Start, vector.Input.Stop
			if !validOperationResult(schemas, define, define.Result, true) {
				t.Fatal("the published define result was refused")
			}
			current := resultInstance(t, start.Result)
			if !hasValidStartResult(start.Result, start.Target, current, schemas) {
				t.Fatal("the published start result was refused")
			}
			if !hasValidStopResult(stop.Result, stop.Target, current, schemas) {
				t.Fatal("the published stop result was refused")
			}
		})
	}
}

// TestDefineStartStopResultsRefusedForAnotherServerOrInstance changes one
// binding of the published valid vector at a time.
func TestDefineStartStopResultsRefusedForAnotherServerOrInstance(t *testing.T) {
	schemas, err := loadWorkflowTestSchemas()
	if err != nil {
		t.Fatal(err)
	}
	vector := loadTypedDefineStartStopVector(t, "typed-define-start-stop-results.json")
	start, stop := vector.Input.Start, vector.Input.Stop
	current := resultInstance(t, start.Result)
	otherInstance := json.RawMessage(strings.Replace(string(current), "instance-paper-001", "instance-paper-002", 1))
	otherServer := json.RawMessage(strings.Replace(string(start.Result), `"server_id": "minecraft-test"`, `"server_id": "minecraft-other"`, 1))
	if string(otherServer) == string(start.Result) {
		t.Fatal("the start result does not name minecraft-test")
	}
	define := vector.Input.Define
	define.OperationType = "server.start"

	checks := map[string]bool{
		"define result under another operation type": validOperationResult(schemas, define, vector.Input.Define.Result, true),
		"start result naming another server":         hasValidStartResult(otherServer, start.Target, current, schemas),
		"start result on a replaced instance":        hasValidStartResult(start.Result, start.Target, otherInstance, schemas),
		"stop result on a replaced instance":         hasValidStopResult(stop.Result, stop.Target, otherInstance, schemas),
		"start result read as a stop result":         hasValidStopResult(start.Result, stop.Target, current, schemas),
	}
	for name, accepted := range checks {
		if accepted {
			t.Errorf("%s was accepted", name)
		}
	}
}
