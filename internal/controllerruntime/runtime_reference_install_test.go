package controllerruntime

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// TestReferenceControllerRejectsContradictoryAlreadyInstalled drives a real
// provision through the running reference controller while the game adapter
// answers game.install with already_installed yet claims the installation
// started (requirements L94, L95). The install output schema forbids that
// pair, so the controller must not treat the install as done: the step's
// outcome is unknown, the operation stops for an operator, game.install is
// not retried, and no execution unit is created.
func TestReferenceControllerRejectsContradictoryAlreadyInstalled(t *testing.T) {
	fixture := prepareReferenceFixture(t)
	controller := fixture.open(t, false)
	cleanupReferenceController(t, controller)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	controller.StartRunner(ctx, nil)

	runReferenceOperation(t, ctx, controller, "server.define", referenceDefinition())
	contradiction := referenceDocument{"outcome": "already_installed", "installation_started": true}
	if err := referenceWriteJSON(filepath.Join(fixture.dir, referenceInstallReplyFile), contradiction); err != nil {
		t.Fatal(err)
	}
	accepted, replayed, err := acceptReferenceOperation(t, ctx, controller, "server.provision", referenceProvisionRequest())
	if err != nil || replayed {
		t.Fatalf("accept server.provision = replayed %v, %v", replayed, err)
	}
	stopped := waitReferenceOperationState(t, ctx, controller, accepted.Record.OperationID, protocolstate.OperationNeedsOperator)

	assertReferenceProblem(t, stopped.Error, referenceDocument{
		"code": "core.reconciliation.operator_required", "category": "safety_blocked",
		"message":      "Automatic reconciliation cannot safely determine the external outcome.",
		"operation_id": stopped.OperationID, "retryable": false,
		"recovery": referenceDocument{"action": "operator_review", "operator_required": true},
	})
	install := assertReferenceStepStatus(t, stopped, "install-game", protocolstate.StepOutcomeUnknown)
	assertReferenceProblem(t, install.Error, referenceDocument{
		"code": "core.adapter.outcome_unknown", "category": "internal",
		"message":      "The adapter call may have taken effect but returned no definitive result.",
		"operation_id": stopped.OperationID, "retryable": false,
		"recovery": referenceDocument{"action": "reconcile", "operator_required": false},
	})
	assertReferenceStepStatus(t, stopped, "create-unit", protocolstate.StepPending)
	assertReferenceCalls(t, fixture.dir, "game", []string{"game.install"})
	assertReferenceCalls(t, fixture.dir, "execution", []string{})

	server, err := controller.Store.GetLogicalServer(referenceEnvironment, referenceServer)
	if err != nil {
		t.Fatal(err)
	}
	if server.Record.LifecycleState == protocolstate.ServerReady {
		t.Fatal("server became ready after a contradictory install result")
	}
}

func assertReferenceStepStatus(t *testing.T, operation store.OperationRecord, stepID string, want protocolstate.StepStatus) store.OperationStep {
	t.Helper()
	for _, step := range operation.Steps {
		if step.StepID == stepID {
			if step.Status != want {
				t.Fatalf("step %s status = %s, want %s", stepID, step.Status, want)
			}
			return step
		}
	}
	t.Fatalf("operation has no step %s", stepID)
	return store.OperationStep{}
}

func assertReferenceProblem(t *testing.T, raw json.RawMessage, want referenceDocument) {
	t.Helper()
	var problem referenceDocument
	if err := json.Unmarshal(raw, &problem); err != nil {
		t.Fatalf("decode problem %s: %v", raw, err)
	}
	if !reflect.DeepEqual(problem, want) {
		t.Fatalf("problem = %v, want %v", problem, want)
	}
}
