package controllerruntime

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// At the same restart boundary, an unexpired readback must remain usable.
// This rules out a restart alone as the cause of the expiry refusal.
func TestReferenceControllerRestartsWithFreshWakeStaging(t *testing.T) {
	c := openColdReference(t)
	pending := c.stopAfterWakeReadback(t, c.wake(c.backup.OperationID))

	c.controller = c.start(t)
	woken := waitReferenceOperation(t, c.ctx, c.controller, pending.OperationID)
	assertReferenceUpgradeIdentity(t, pending, woken)
	c.requireNewCalls(t, map[string]int{"storage.object.get": 1, "hosting.instance.create": 1,
		"game.restore": 1, "execution.unit.start": 1, "hosting.instance.destroy": 0})
	c.requireRestoredReady(t, woken)
}

// The backup was verified and read, but its local copy expired while the
// controller was down. Only a new request may fetch it again and create a VM.
func TestReferenceControllerRestartsWithExpiredWakeStaging(t *testing.T) {
	c := openColdReference(t)
	request := c.wake(c.backup.OperationID)
	pending := c.stopAfterWakeReadback(t, request)
	c.expireWakeStaging(t)

	failed := c.restartExpiredWake(t, request, pending)
	c.requireNewCalls(t, map[string]int{"hosting.instance.create": 0, "hosting.instance.find_by_resource_key": 0})
	if _, err := c.controller.Store.GetCapacityReservation(failed.OperationID); !errors.Is(err, store.ErrCapacityNotFound) {
		t.Fatalf("capacity after expired wake = %v, want none", err)
	}
	requireReferenceServerState(t, c.controller, protocolstate.ServerDestroyed)

	request.key = "fresh-after-expiry"
	woken := runKeyedReferenceOperation(t, c.ctx, c.controller, request)
	c.requireNewCalls(t, map[string]int{"storage.object.get": 2, "hosting.instance.create": 1,
		"game.restore": 1, "execution.unit.start": 1, "hosting.instance.destroy": 0})
	c.requireRestoredReady(t, woken)
}

// Once the provider applied the create, expiry must leave the VM visible
// and counted against capacity even though the world cannot be restored.
func TestReferenceControllerReconcilesLostCreateAfterWakeStagingExpires(t *testing.T) {
	c := openColdReference(t)
	request := c.wake(c.backup.OperationID)
	interrupted := c.interrupt(t, c.controller, "hosting.instance.create", request)
	c.expireWakeStaging(t)

	failed := c.restartExpiredWake(t, request, interrupted)
	c.requireNewCalls(t, map[string]int{"hosting.instance.create": 1, "hosting.instance.find_by_resource_key": 1})
	assertReferenceStepStatus(t, failed, "create-instance", protocolstate.StepSucceeded)
	server := requireReferenceServerState(t, c.controller, protocolstate.ServerFailed)
	instance := referenceInstance()
	instance["external_id"] = referenceReplacement
	if !sameReferenceJSON(server.InstanceRef, referenceJSON(t, instance)) {
		t.Fatalf("failed wake retained instance %s, want %v", server.InstanceRef, instance)
	}
	if server.DataGenerationStatus != "unknown" {
		t.Fatalf("generation status = %q, want unknown before restore", server.DataGenerationStatus)
	}
	slot, err := c.controller.Store.GetCapacityReservation(failed.OperationID)
	if err != nil || slot.State != store.CapacityActive || slot.ProviderInstanceID != referenceReplacement {
		t.Fatalf("capacity after expiry = %q for %q, error %v, want active for %q", slot.State, slot.ProviderInstanceID, err, referenceReplacement)
	}
}

// Drive the real engine without its background runner so the stop is at a
// durable boundary, before any provider create attempt.
func (c *coldReference) stopAfterWakeReadback(t *testing.T, request referenceRequest) store.OperationRecord {
	t.Helper()
	if err := c.controller.Close(); err != nil {
		t.Fatal(err)
	}
	controller := c.f.openConfig(t, c.text)
	cleanupReferenceController(t, controller)
	accepted, replay, err := acceptKeyedReferenceOperation(t, c.ctx, controller, request)
	if err != nil || replay {
		t.Fatalf("accept wake: replay=%t err=%v", replay, err)
	}
	for range len(accepted.Record.Steps) {
		next, err := controller.Engine.Advance(c.ctx, accepted.Record.OperationID)
		if err != nil {
			t.Fatal(err)
		}
		if referenceStep(t, next.Record, "read-backup-object-0").Status != protocolstate.StepSucceeded {
			continue
		}
		assertReferenceStepStatus(t, next.Record, "create-instance", protocolstate.StepPending)
		assertReferenceLock(t, controller.Store, next.Record.OperationID)
		if err := controller.Close(); err != nil {
			t.Fatal(err)
		}
		return next.Record
	}
	t.Fatal("wake did not finish the backup readback")
	return store.OperationRecord{}
}

// Age only this wake's staging tree beyond the fixture's ten-minute lifetime.
// Leave the bytes intact so the restarted broker must actually enforce expiry.
func (c *coldReference) expireWakeStaging(t *testing.T) {
	t.Helper()
	aged := time.Now().Add(-time.Hour)
	worlds := 0
	for _, name := range referenceStagedOperations(t, c.f.dir) {
		if slices.Contains(c.staged, name) {
			continue
		}
		root := filepath.Join(c.f.dir, "backup-staging", name)
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if filepath.Ext(path) == ".bin" {
				worlds++
			}
			return os.Chtimes(path, aged, aged)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if worlds != 1 {
		t.Fatalf("aged %d staged objects, want one", worlds)
	}
}

func (c *coldReference) restartExpiredWake(t *testing.T, request referenceRequest, pending store.OperationRecord) store.OperationRecord {
	t.Helper()
	c.controller = c.start(t)
	failed := waitReferenceOperationState(t, c.ctx, c.controller, pending.OperationID, protocolstate.OperationFailed)
	assertReferenceUpgradeIdentity(t, pending, failed)
	prior, replay, err := acceptKeyedReferenceOperation(t, c.ctx, c.controller, request)
	if err != nil || !replay || prior.Record.OperationID != failed.OperationID || !bytes.Equal(prior.Record.Error, failed.Error) {
		t.Fatalf("expired wake replay = %q, replay %t, error %v", prior.Record.OperationID, replay, err)
	}
	if code := referenceErrorCode(t, failed); code != "core.restore.readback_unusable" {
		t.Fatalf("expired wake failed with %q, want core.restore.readback_unusable", code)
	}
	c.requireNewCalls(t, map[string]int{"storage.object.get": 1, "hosting.instance.destroy": 0,
		"game.restore": 0, "execution.unit.create": 0, "execution.unit.start": 0})
	requireReferenceLockReleased(t, c.controller)
	c.requireNoStagedWake(t)
	backup, err := c.controller.Store.GetOperation(c.backup.OperationID)
	if err != nil || !bytes.Equal(backup.Record.Result, c.backup.Result) {
		t.Fatalf("verified backup changed after expiry: %v", err)
	}
	assertReferenceBackupManifest(t, c.f.dir, backup.Record, c.destroyed.DataGenerationID)
	return failed
}
