package controllerruntime

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/capturestream"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

// Exercise the fault itself even on hosts without the Linux stream transport.
// Only the bytes on the wire change. The adapter still claims the full world.
func TestReferenceShortCaptureFixture(t *testing.T) {
	p := &referenceProvider{directory: t.TempDir()}
	checkReferenceCapture(t, p, referenceBackupWorld)
	interruptReferenceCapture(t, p.directory)
	checkReferenceCapture(t, p, referenceBackupWorld[:len(referenceBackupWorld)-1])
}

func checkReferenceCapture(t *testing.T, p *referenceProvider, want string) {
	t.Helper()
	sink, err := os.CreateTemp(p.directory, "capture-")
	if err != nil {
		t.Fatal(err)
	}
	ctx := adapter.RequestContext{StreamTransfers: []capturestream.Reference{{TransferID: "world"}}}
	ctx.SetStreamDestinations(map[string]io.WriteCloser{"world": sink})
	result, err := p.captureBackup(ctx, referenceDocument{}, "2026-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(sink.Name())
	if err != nil || string(data) != want {
		t.Fatalf("capture produced %d bytes, want %d: %v", len(data), len(want), err)
	}
	if result["size_bytes"] != len(referenceBackupWorld) || result["stream_completed"] != true || result["outcome"] != "captured" {
		t.Fatalf("unexpected capture response: %v", result)
	}
	checksum, ok := result["checksum"].(referenceDocument)
	if !ok || !maps.Equal(checksum, p.referenceBackupChecksum()) {
		t.Fatal("capture no longer claims the full checksum")
	}
}

func interruptReferenceCapture(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, referenceShortCapture), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

type verifiedBackupScenario struct {
	interruptedReferenceController
	good       store.OperationRecord
	resumed    store.LogicalServer
	generation string
}

func startVerifiedBackup(t *testing.T) (verifiedBackupScenario, *Runtime) {
	t.Helper()
	requireReferenceLocalStreams(t)
	f := prepareReferenceFixture(t)
	c := newInterruptedReference(t, f, f.backupConfigText(t, privateReferenceStreamRoot(t))+referenceAllowDestroyYAML)
	controller := c.start(t)
	original := provisionReferenceBackupServer(t, c.ctx, controller)
	good := runReferenceBackup(t, c.ctx, controller)
	resumed := assertReferenceBackupResult(t, controller, good)
	if resumed.DataGenerationID != resumedBackupGeneration(good.OperationID, original.DataGenerationID) {
		t.Fatal("first backup did not resume into a new generation")
	}
	assertReferenceBackupManifest(t, f.dir, good, original.DataGenerationID)

	return verifiedBackupScenario{c, good, resumed, original.DataGenerationID}, controller
}

// A backup of the old generation remains restorable but cannot justify
// destroying the newer world. No approval is granted and no VM is deleted.
func TestReferenceControllerHoldsShortCaptureAcrossRestart(t *testing.T) {
	c, controller := startVerifiedBackup(t)
	interruptReferenceCapture(t, c.f.dir)
	request := referenceRequest{"server.backup", "short-capture", referenceBackupRequest()}
	next, replay, err := acceptKeyedReferenceOperation(t, c.ctx, controller, request)
	if err != nil || replay || next.Record.OperationID == c.good.OperationID {
		t.Fatalf("second backup was not independently accepted: replay=%t err=%v", replay, err)
	}
	held := waitReferenceOperationState(t, c.ctx, controller, next.Record.OperationID, protocolstate.OperationNeedsOperator)
	boundary := backupBoundary{"capture", "upload"}
	assertUncertainBackup(t, controller, held, boundary)
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}

	before := referenceCallCounts(t, c.f.dir)
	reopened := c.start(t)
	c.assertHeldReplay(t, reopened, request, held.OperationID, boundary)
	c.assertBackupEffects(t, before, []string{"storage.object.put", "storage.object.get"})
}

type backupBoundary struct{ uncertain, pending string }

func (c verifiedBackupScenario) assertHeldReplay(t *testing.T, controller *Runtime, request referenceRequest, id string, boundary backupBoundary) {
	t.Helper()
	again, replay, err := acceptKeyedReferenceOperation(t, c.ctx, controller, request)
	if err != nil || !replay || again.Record.OperationID != id {
		t.Fatalf("reopened backup lost its identity: replay=%t err=%v", replay, err)
	}
	assertUncertainBackup(t, controller, again.Record, boundary)
	assertRetainedBackup(t, controller, c.good, id, c.resumed)
	assertReferenceBackupManifest(t, c.f.dir, c.good, c.generation)
}

func assertUncertainBackup(t *testing.T, controller *Runtime, op store.OperationRecord, boundary backupBoundary) {
	t.Helper()
	if op.Status != protocolstate.OperationNeedsOperator || len(op.Result) != 0 {
		t.Fatalf("interrupted backup status=%s result=%s", op.Status, op.Result)
	}
	var problem struct{ Code, Message string }
	if err := json.Unmarshal(op.Error, &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Code != "core.reconciliation.operator_required" || problem.Message != "Automatic reconciliation cannot safely determine the external outcome." {
		t.Fatalf("unexpected backup hold: %s", op.Error)
	}
	current, next := boundary.uncertain, boundary.pending
	held := assertReferenceStepStatus(t, op, referenceBackupStepID(current), protocolstate.StepOutcomeUnknown)
	pending := assertReferenceStepStatus(t, op, referenceBackupStepID(next), protocolstate.StepPending)
	if held.Attempt != 1 || pending.Attempt != 0 || len(held.Output) != 0 {
		t.Fatalf("expected one uncertain %s without output and no %s attempts", current, next)
	}
	assertReferenceLock(t, controller.Store, op.OperationID)
}

func assertRetainedBackup(t *testing.T, controller *Runtime, good store.OperationRecord, heldID string, resumed store.LogicalServer) {
	t.Helper()
	server := requireReferenceServerState(t, controller, protocolstate.ServerBackingUp)
	if server.DataGenerationID != resumed.DataGenerationID || !bytes.Equal(server.InstanceRef, resumed.InstanceRef) {
		t.Fatal("held backup changed the instance or generation")
	}
	restore, err := workflow.NewStoredRestoreBackupResolver(controller.Store, controller.Schemas, refusedRestoreObjects{})
	if err != nil {
		t.Fatal(err)
	}
	verified, err := restore.ResolveServerRestoreBackup(t.Context(), server, server.StorageProfile, good.OperationID)
	if err != nil || !verified.IntegrityVerified || !bytes.Equal(verified.Result, good.Result) {
		t.Fatalf("last verified backup changed across restart: %v", err)
	}
	const unverified = "selected operation is not a completed backup of this server and environment"
	_, err = restore.ResolveServerRestoreBackup(t.Context(), server, server.StorageProfile, heldID)
	if err == nil || err.Error() != unverified {
		t.Fatalf("restore lookup of held capture: %v", err)
	}
	assertNoDestroyEvidence(t, controller, server, map[string]string{
		good.OperationID: "stored backup does not prove the current generation of the exact instance",
		heldID:           unverified,
	})
}

func assertNoDestroyEvidence(t *testing.T, controller *Runtime, server store.LogicalServer, refusals map[string]string) {
	t.Helper()
	destroy, err := workflow.NewStoredDestroyBackupResolver(controller.Store, controller.Schemas, controller.referenceProfiles)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range refusals {
		_, err := destroy.ResolveVerifiedServerBackup(t.Context(), server, server.StorageProfile, id)
		if err == nil || err.Error() != want {
			t.Fatalf("destroy lookup of %s: %v, want %s", id, err, want)
		}
	}
}

func (c verifiedBackupScenario) assertBackupEffects(t *testing.T, before map[string]int, storage []string) []referenceCall {
	t.Helper()
	dir := c.f.dir
	if !maps.Equal(before, referenceCallCounts(t, dir)) {
		t.Fatal("reopening or replaying the held backup dispatched an adapter")
	}
	calls := assertReferenceCalls(t, dir, "storage", storage)
	if referenceCallCapabilities(t, dir, "game", "game.backup.capture") != 2 ||
		referenceCallCapabilities(t, dir, "game", "game.backup.validate") != 1 ||
		referenceCallCapabilities(t, dir, "hosting", "hosting.instance.destroy") != 0 {
		t.Fatal("expected two captures, one validation and no instance destruction")
	}
	data, err := os.ReadFile(filepath.Join(dir, referenceStoredObjectFile))
	if err != nil || string(data) != referenceBackupWorld {
		t.Fatalf("verified world did not survive: %v", err)
	}
	return calls
}
