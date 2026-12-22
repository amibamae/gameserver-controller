package controllerruntime

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/capturestream"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Corrupt only the second download. Storage still claims a complete transfer
// and the original checksum, and the first version must still read correctly.
func TestReferenceCorruptReadbackFixture(t *testing.T) {
	p := &referenceProvider{directory: t.TempDir()}
	first := putFixtureObject(t, p, "first", "verified world")
	dir := prepareCorruptReadback(t, p.directory)
	second := putFixtureObject(t, p, "second", referenceBackupWorld)
	sink, err := os.CreateTemp(p.directory, "readback-")
	if err != nil {
		t.Fatal(err)
	}
	ctx := adapter.RequestContext{StreamTransfers: []capturestream.Reference{{TransferID: "download"}}}
	ctx.SetStreamDestinations(map[string]io.WriteCloser{"download": sink})
	input := referenceDocument{"object_ref": second["object_ref"]}
	result, err := p.getObject(ctx, input, "2026-01-01T00:00:01Z")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(referenceBackupWorld))
	want := referenceDocument{"algorithm": "sha256", "digest": hex.EncodeToString(sum[:])}
	if result["transfer_state"] != "complete" || result["bytes_sent"] != len(referenceBackupWorld) ||
		!reflect.DeepEqual(result["computed_checksum"], want) {
		t.Fatalf("unexpected readback claims: %v", result)
	}
	data, err := os.ReadFile(sink.Name())
	if err != nil || len(data) != len(referenceBackupWorld) || string(data) == referenceBackupWorld {
		t.Fatalf("expected same-length corrupt bytes, got %q: %v", data, err)
	}
	assertSecondObject(t, dir, "second", false)
	checkFixtureObject(t, p, first, "verified world")
}

func prepareCorruptReadback(t *testing.T, root string) string {
	t.Helper()
	dir := prepareSecondObject(t, root, false)
	if err := os.WriteFile(filepath.Join(dir, referenceCorruptReadback), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A checksum failure is terminal. Even after restart, the failed version
// cannot replace the last recovery point or justify deleting the current VM.
func TestReferenceControllerRetainsBackupAfterCorruptReadback(t *testing.T) {
	c, controller := startVerifiedBackup(t)
	dir := prepareCorruptReadback(t, c.f.dir)
	request := referenceRequest{"server.backup", "corrupt-readback", referenceBackupRequest()}
	accepted, replay, err := acceptKeyedReferenceOperation(t, c.ctx, controller, request)
	if err != nil || replay || accepted.Record.OperationID == c.good.OperationID {
		t.Fatalf("second backup was not independently accepted: replay=%t err=%v", replay, err)
	}
	id := accepted.Record.OperationID
	failed := waitReferenceOperationState(t, c.ctx, controller, id, protocolstate.OperationFailed)
	var problem struct{ Code, Message string }
	if err := json.Unmarshal(failed.Error, &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Code != "core.adapter.invocation_failed" || problem.Message != "The adapter call failed before a side effect was confirmed." {
		t.Fatalf("unexpected readback failure: %s", failed.Error)
	}
	assertReferenceBackupRefused(t, failed)
	requireReferenceLockReleased(t, controller)
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}

	before := referenceCallCounts(t, c.f.dir)
	reopened := c.start(t)
	c.assertFailedReadbackReplay(t, reopened, request, failed)
	stopped := c.assertRecoverySelection(t, reopened, id, protocolstate.ServerStopped)
	destroyWith := referenceDestroyApprovals(t, reopened, stopped)
	assertReferenceDestroyRefused(t, c.ctx, reopened, destroyWith(c.good.OperationID), staleReferenceBackupError)
	assertReferenceDestroyRefused(t, c.ctx, reopened, destroyWith(id), incompleteReferenceBackupError)

	calls := c.assertBackupEffects(t, before, []string{"storage.object.put", "storage.object.get", "storage.object.put", "storage.object.get"})
	key := referenceServer + "/" + id + "/" + referenceBackupDataSet
	assertUploadTarget(t, calls[2].Input, key)
	assertSecondObject(t, dir, key, false)
	assertCorruptReadbackSource(t, calls[3], dir)
	if referenceCallCapabilities(t, c.f.dir, "execution", "execution.unit.start") != 2 {
		t.Fatal("expected only provision and the first backup to start the game")
	}
}

func assertCorruptReadbackSource(t *testing.T, call referenceCall, dir string) {
	t.Helper()
	var input referenceDocument
	if err := json.Unmarshal(call.Input, &input); err != nil {
		t.Fatal(err)
	}
	var stored referenceDocument
	if err := referenceReadJSON(filepath.Join(dir, referenceStoredRefFile), &stored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(input["object_ref"], stored) {
		t.Fatalf("readback requested %v, want the second stored version %v", input["object_ref"], stored)
	}
}

func (c verifiedBackupScenario) assertFailedReadbackReplay(t *testing.T, reopened *Runtime, request referenceRequest, failed store.OperationRecord) {
	t.Helper()
	id := failed.OperationID
	again, replay, err := acceptKeyedReferenceOperation(t, c.ctx, reopened, request)
	if err != nil || !replay || again.Record.OperationID != id || again.Record.Status != protocolstate.OperationFailed {
		t.Fatalf("expected replay of failed %s, got %s (%s), replay=%t err=%v", id, again.Record.OperationID, again.Record.Status, replay, err)
	}
	if !bytes.Equal(again.Record.Error, failed.Error) || !bytes.Equal(again.Record.Result, failed.Result) {
		t.Fatal("failed backup outcome changed across restart")
	}
	assertReferenceBackupRefused(t, again.Record)
	requireReferenceLockReleased(t, reopened)
}
