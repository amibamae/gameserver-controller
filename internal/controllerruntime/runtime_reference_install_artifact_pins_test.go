package controllerruntime

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// An adapter can make a schema-valid claim that all returned artifacts are
// verified. Only the signed release manifest can authorize unit creation.
func TestReferenceControllerRejectsInstallOutsideSignedArtifactPins(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reference process adapters require Unix executable file modes")
	}
	pinned := referenceArtifactChecksum()
	otherChecksum := referenceDocument{"algorithm": "sha256", "digest": strings.Repeat("d", 64)}
	cases := []struct {
		name      string
		artifacts []referenceDocument
	}{
		{"substituted checksum", []referenceDocument{verifiedReferenceArtifact("server-jar", otherChecksum)}},
		{"substituted artifact", []referenceDocument{verifiedReferenceArtifact("other-jar", pinned)}},
		{"extra artifact", []referenceDocument{
			verifiedReferenceArtifact("server-jar", pinned), verifiedReferenceArtifact("other-jar", pinned),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := prepareReferenceFixture(t)
			controller := fixture.open(t, false)
			cleanupReferenceController(t, controller)
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			controller.StartRunner(ctx, nil)
			runReferenceOperation(t, ctx, controller, "server.define", referenceDefinition())
			override := referenceDocument{"artifact_results": tc.artifacts}
			if err := referenceWriteJSON(filepath.Join(fixture.dir, referenceInstallReplyFile), override); err != nil {
				t.Fatal(err)
			}
			blocked := runReferenceProvisionUntilPinRefusal(t, ctx, controller)
			assertReferenceInstallPinRefusal(t, controller, blocked)
			assertReferenceCalls(t, fixture.dir, "game", []string{"game.install"})
			assertReferenceCalls(t, fixture.dir, "execution", []string{})
		})
	}
}

func verifiedReferenceArtifact(id string, checksum referenceDocument) referenceDocument {
	return referenceDocument{
		"artifact_id": id, "result": "verified", "expected_checksum": checksum, "observed_checksum": checksum,
	}
}

func runReferenceProvisionUntilPinRefusal(t *testing.T, ctx context.Context, controller *Runtime) store.OperationRecord {
	t.Helper()
	accepted, replayed, err := acceptReferenceOperation(t, ctx, controller, "server.provision", referenceProvisionRequest())
	if err != nil || replayed {
		t.Fatalf("accept server.provision = replayed %v, %v", replayed, err)
	}
	return waitReferenceOperationState(t, ctx, controller, accepted.Record.OperationID, protocolstate.OperationNeedsOperator)
}

func assertReferenceInstallPinRefusal(t *testing.T, controller *Runtime, blocked store.OperationRecord) {
	t.Helper()
	assertReferenceProblem(t, blocked.Error, referenceDocument{
		"code": "core.safety.precondition_unmet", "category": "safety_blocked",
		"message":      "Workflow preconditions or authorization are not currently satisfied.",
		"operation_id": blocked.OperationID, "retryable": false,
		"recovery": referenceDocument{"action": "operator_review", "operator_required": true},
	})
	assertReferenceStepStatus(t, blocked, "install-game", protocolstate.StepSucceeded)
	create := assertReferenceStepStatus(t, blocked, "create-unit", protocolstate.StepPending)
	if create.Attempt != 0 || len(blocked.Result) != 0 {
		t.Fatalf("pin refusal recorded a unit dispatch or terminal result: attempt %d, result %s", create.Attempt, blocked.Result)
	}
	assertReferenceLock(t, controller.Store, blocked.OperationID)
	server, err := controller.Store.GetLogicalServer(referenceEnvironment, referenceServer)
	if err != nil {
		t.Fatal(err)
	}
	if server.Record.LifecycleState != protocolstate.ServerPreparing || len(server.Record.InstanceRef) == 0 {
		t.Fatalf("pin refusal projected %s with instance %s, want preparing with the created instance retained", server.Record.LifecycleState, server.Record.InstanceRef)
	}
}
