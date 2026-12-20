package controllerruntime

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/approval"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// referenceProvisionRestoreYAML opts the staging reference server in to
// provisioning a fresh VM from its own verified backup.
const referenceProvisionRestoreYAML = referenceRestoreYAML + "          provision_from_backup: true\n"

// coldReference is a normally built reference controller whose server was
// backed up offline and destroyed, so only the stored backup holds its world.
type coldReference struct {
	interruptedReferenceController
	controller *Runtime
	backup     store.OperationRecord
	destroyed  store.LogicalServer
	calls      map[string]int
	staged     []string
}

func openColdReference(t *testing.T) *coldReference {
	t.Helper()
	requireReferenceLocalStreams(t)
	f := prepareReferenceFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	c := &coldReference{interruptedReferenceController: interruptedReferenceController{f: f, ctx: ctx,
		text: f.backupConfigText(t, privateReferenceStreamRoot(t)) + referenceProvisionRestoreYAML + referenceAllowDestroyYAML}}
	c.controller = c.start(t)
	backup, _ := prepareInterruptibleBackup(t, c.interruptedReferenceController, c.controller)
	c.destroyFrom(t, backup, "server.destroy")
	return c
}

// destroyFrom destroys the stopped server with an exact approval naming its
// verified backup.
func (c *coldReference) destroyFrom(t *testing.T, backup store.OperationRecord, key string) {
	t.Helper()
	stopped := requireReferenceServerState(t, c.controller, protocolstate.ServerStopped)
	manager, err := approval.NewManager(c.controller.Store)
	if err != nil {
		t.Fatal(err)
	}
	exact := grantReferenceApproval(t, manager, approval.Plan{Action: "server.destroy", ServerID: referenceServer,
		EnvironmentID: referenceEnvironment, InstanceRef: stopped.InstanceRef, BackupID: backup.OperationID,
		BackupProfile: referenceStorage, DataGenerationID: stopped.DataGenerationID})
	request := referenceDestroyRequest(backup.OperationID, exact)
	request["expected_instance_ref"] = stopped.InstanceRef
	runKeyedReferenceOperation(t, c.ctx, c.controller, referenceRequest{"server.destroy", key, request})
	c.backup, c.destroyed = backup, requireReferenceServerState(t, c.controller, protocolstate.ServerDestroyed)
	c.calls = referenceCapabilityCounts(t, c.f.dir)
	c.staged = referenceStagedOperations(t, c.f.dir)
}

// referenceCapabilityCounts counts every adapter call by capability.
func referenceCapabilityCounts(t *testing.T, directory string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, category := range []string{"hosting", "execution", "game", "storage"} {
		for _, call := range referenceCalls(t, directory, category) {
			counts[call.Capability]++
		}
	}
	return counts
}

func (c *coldReference) wake(backupID string) referenceRequest { return referenceWakeRequest(backupID) }

// referenceWakeRequest is the provision request that restores backupID onto a
// fresh VM.
func referenceWakeRequest(backupID string) referenceRequest {
	parameters := referenceProvisionRequest()
	parameters["restore_backup_id"] = backupID
	return referenceRequest{"server.provision", "cold-wake", parameters}
}

// newCalls counts the calls of capability since the server was destroyed.
func (c *coldReference) newCalls(t *testing.T, capability string) int {
	t.Helper()
	return referenceCapabilityCounts(t, c.f.dir)[capability] - c.calls[capability]
}

func (c *coldReference) requireNewCalls(t *testing.T, want map[string]int) {
	t.Helper()
	for capability, count := range want {
		if got := c.newCalls(t, capability); got != count {
			t.Errorf("%s was called %d times for the wake, want %d", capability, got, count)
		}
	}
}

// requireRestoredReady checks that the fresh VM holds the exact world under a
// new data generation and that the server is durably ready.
func (c *coldReference) requireRestoredReady(t *testing.T, woken store.OperationRecord) {
	t.Helper()
	server := assertReferenceResult(t, c.controller, woken, protocolstate.ServerReady)
	instance := referenceInstance()
	instance["external_id"] = referenceReplacement
	if !sameReferenceJSON(server.InstanceRef, referenceJSON(t, instance)) {
		t.Fatalf("ready server instance = %s, want the fresh VM %v", server.InstanceRef, instance)
	}
	if server.DataGenerationStatus != "known" || server.DataGenerationID == "" || server.DataGenerationID == c.destroyed.DataGenerationID {
		t.Fatalf("restored generation = %q (%s), want a new known generation after %q", server.DataGenerationID,
			server.DataGenerationStatus, c.destroyed.DataGenerationID)
	}
	assertReferenceRestoredBytes(t, c.f.dir)
	c.requireNoStagedWake(t)
}

// requireNoStagedWake checks that a finished wake left no world bytes in
// controller staging. A backup's own artifacts stay until they expire. The
// engine removes a wake's staging just after it commits the terminal state,
// so the check waits up to five seconds for that removal.
func (c *coldReference) requireNoStagedWake(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	staged := referenceStagedOperations(t, c.f.dir)
	for !slices.Equal(staged, c.staged) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		staged = referenceStagedOperations(t, c.f.dir)
	}
	if !slices.Equal(staged, c.staged) {
		t.Errorf("controller staging holds operations %v after the wake, want %v", staged, c.staged)
	}
}

func referenceStagedOperations(t *testing.T, directory string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(directory, "backup-staging"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// TestReferenceControllerRestoresAFreshVMBeforePaperStarts provisions a
// destroyed server from its backup. The exact object is read back and
// verified before the provider create, restored before the unit exists, and
// the server is ready only after that. The woken server then keeps working.
func TestReferenceControllerRestoresAFreshVMBeforePaperStarts(t *testing.T) {
	c := openColdReference(t)
	woken := runKeyedReferenceOperation(t, c.ctx, c.controller, c.wake(c.backup.OperationID))

	var order []string
	for _, step := range woken.Steps {
		order = append(order, step.CapabilityName)
	}
	want := []string{"game.compatibility.check", "storage.object.get", "hosting.instance.create", "hosting.instance.wait",
		"hosting.bootstrap.deliver", "hosting.bootstrap.inspect", "game.install", "game.restore", "game.restore.inspect",
		"execution.unit.create", "execution.unit.start", "execution.unit.inspect", "game.readiness.check"}
	if !slices.Equal(order, want) {
		t.Fatalf("durable steps = %v, want %v", order, want)
	}
	c.requireNewCalls(t, map[string]int{"storage.object.get": 1, "hosting.instance.create": 1, "game.restore": 1, "execution.unit.start": 1})
	c.requireRestoredReady(t, woken)
	requireReferenceTransitions(t, c.controller, woken.OperationID, []protocolstate.ServerState{protocolstate.ServerProvisioning,
		protocolstate.ServerPreparing, protocolstate.ServerRestoring, protocolstate.ServerStarting, protocolstate.ServerValidating, protocolstate.ServerReady})

	runKeyedReferenceOperation(t, c.ctx, c.controller, referenceRequest{"server.stop", "stop-after-wake", referenceDocument{"drain": false}})
	runKeyedReferenceOperation(t, c.ctx, c.controller, referenceRequest{"server.backup", "backup-after-wake", referenceBackupRequest()})
	requireReferenceServerState(t, c.controller, protocolstate.ServerStopped)
}

func requireReferenceTransitions(t *testing.T, controller *Runtime, operationID string, want []protocolstate.ServerState) {
	t.Helper()
	server, err := controller.Store.GetLogicalServer(referenceEnvironment, referenceServer)
	if err != nil {
		t.Fatal(err)
	}
	var states []protocolstate.ServerState
	for _, event := range server.Record.LifecycleEvents {
		if event.OperationID == operationID {
			states = append(states, event.ToState)
		}
	}
	if !slices.Equal(states, want) {
		t.Fatalf("operation %s moved the server through %v, want %v", operationID, states, want)
	}
}

// TestReferenceControllerRefusesAWakeFromTheWrongBackup names a missing
// backup, an operation that is no backup and a backup of an earlier data
// generation. Planning refuses each before any adapter call.
func TestReferenceControllerRefusesAWakeFromTheWrongBackup(t *testing.T) {
	c := openColdReference(t)
	first := c.backup.OperationID
	runKeyedReferenceOperation(t, c.ctx, c.controller, c.wake(first))
	runKeyedReferenceOperation(t, c.ctx, c.controller, referenceRequest{"server.stop", "second-stop", referenceDocument{"drain": false}})
	second := runKeyedReferenceOperation(t, c.ctx, c.controller, referenceRequest{"server.backup", "second-backup", referenceBackupRequest()})
	c.destroyFrom(t, second, "second-destroy")

	for _, refused := range []struct{ name, backupID, want string }{
		{"missing", "no-such-backup", "selected operation is not a completed backup of this server and environment"},
		{"not a backup", c.destroyed.LifecycleEvents[0].OperationID, "selected operation is not a completed backup of this server and environment"},
		{"earlier generation", first, "the selected backup does not hold the destroyed server's last data generation"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			request := c.wake(refused.backupID)
			request.key = "refused-" + strings.ReplaceAll(refused.name, " ", "-")
			c.requireRefusedPlan(t, request, refused.want)
		})
	}
}

// TestReferenceControllerKeepsABackupWithItsOwnServer defines a second server
// with the same opted-in profile. A new server ID does not give it access to
// the first server's backup.
func TestReferenceControllerKeepsABackupWithItsOwnServer(t *testing.T) {
	c := openColdReference(t)
	if err := c.controller.Close(); err != nil {
		t.Fatal(err)
	}
	_, server, found := strings.Cut(c.text, "servers:\n")
	if !found {
		t.Fatal("reference config has no servers")
	}
	server = replaceReferenceConfig(t, server, "  - id: "+referenceServer, "  - id: "+referenceOptOutServer)
	c.text += replaceReferenceConfig(t, server, "        unit_id: "+referenceUnit, "        unit_id: other-unit.service")
	c.controller = c.start(t)
	waitReferenceOperation(t, c.ctx, c.controller, acceptUnrelatedReferenceDefinition(t, c.ctx, c.controller))

	before := referenceCapabilityCounts(t, c.f.dir)
	request := c.wake(c.backup.OperationID).parameters
	request["server_id"] = referenceOptOutServer
	_, _, err := referenceRecoveryAdmission{server: referenceOptOutServer, operation: "server.provision", parameters: request}.submit(t, c.ctx, c.controller)
	if want := "selected operation is not a completed backup of this server and environment"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("provision from another server's backup = %v, want refusal containing %q", err, want)
	}
	if after := referenceCapabilityCounts(t, c.f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("refused provision reached adapters: %v -> %v", before, after)
	}
}

func (c *coldReference) requireRefusedPlan(t *testing.T, request referenceRequest, want string) {
	t.Helper()
	before := referenceCapabilityCounts(t, c.f.dir)
	_, _, err := acceptKeyedReferenceOperation(t, c.ctx, c.controller, request)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("wake = %v, want refusal containing %q", err, want)
	}
	if after := referenceCapabilityCounts(t, c.f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("refused wake reached adapters: %v -> %v", before, after)
	}
	requireReferenceServerState(t, c.controller, protocolstate.ServerDestroyed)
}

// TestReferenceControllerNeverStartsPaperFromABadStoredObject corrupts,
// removes or re-versions the stored object. No VM is created, no capacity is
// reserved and nothing starts. The server stays destroyed, so a later wake
// works once the object is intact again.
func TestReferenceControllerNeverStartsPaperFromABadStoredObject(t *testing.T) {
	for _, bad := range []struct {
		name   string
		status protocolstate.OperationStatus
		code   string
		spoil  func(*testing.T, string)
	}{
		{"same-size corruption", protocolstate.OperationFailed, "core.adapter.invocation_failed", spoilWithCorruption},
		{"missing object", protocolstate.OperationFailed, "core.adapter.invocation_failed", spoilByRemoval},
		{"different version", protocolstate.OperationFailed, "core.adapter.invocation_failed", spoilVersion},
	} {
		t.Run(bad.name, func(t *testing.T) {
			c := openColdReference(t)
			bad.spoil(t, c.f.dir)
			request := c.wake(c.backup.OperationID)
			accepted, _, err := acceptKeyedReferenceOperation(t, c.ctx, c.controller, request)
			if err != nil {
				t.Fatal(err)
			}
			stopped := waitReferenceOperationState(t, c.ctx, c.controller, accepted.Record.OperationID, bad.status)
			if code := referenceErrorCode(t, stopped); code != bad.code {
				t.Errorf("wake stopped with %q, want %q", code, bad.code)
			}
			c.requireNewCalls(t, map[string]int{"hosting.instance.create": 0, "game.install": 0, "game.restore": 0, "execution.unit.create": 0, "execution.unit.start": 0})
			if reservation, err := c.controller.Store.GetCapacityReservation(stopped.OperationID); err == nil {
				t.Errorf("wake without a VM reserved capacity: %+v", reservation)
			}
			requireReferenceServerState(t, c.controller, protocolstate.ServerDestroyed)
			c.requireNoStagedWake(t)
		})
	}
}

func spoilWithCorruption(t *testing.T, directory string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, referenceCorruptReadback), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func spoilByRemoval(t *testing.T, directory string) {
	t.Helper()
	if err := os.Remove(filepath.Join(directory, referenceStoredObjectFile)); err != nil {
		t.Fatal(err)
	}
}

func spoilVersion(t *testing.T, directory string) {
	t.Helper()
	path := filepath.Join(directory, referenceStoredRefFile)
	var stored referenceDocument
	if err := referenceReadJSON(path, &stored); err != nil {
		t.Fatal(err)
	}
	stored["version_id"] = "stored-v2"
	if err := referenceWriteJSON(path, stored); err != nil {
		t.Fatal(err)
	}
}

// TestReferenceControllerRecoversALostWakeCreateWithoutASecondVM loses the
// provider's create reply after the replacement VM exists and restarts the
// controller. Reconciliation finds that VM by its resource key, and the
// already verified backup is restored without another create or readback.
func TestReferenceControllerRecoversALostWakeCreateWithoutASecondVM(t *testing.T) {
	c := openColdReference(t)
	interrupted := c.interrupt(t, c.controller, "hosting.instance.create", c.wake(c.backup.OperationID))
	c.requireNewCalls(t, map[string]int{"hosting.instance.create": 1, "game.restore": 0, "execution.unit.start": 0})

	c.controller = c.start(t)
	woken := waitReferenceOperation(t, c.ctx, c.controller, interrupted.OperationID)
	if create := referenceStep(t, woken, "create-instance"); create.Attempt != 1 {
		t.Fatalf("create attempt = %d, want the original attempt", create.Attempt)
	}
	c.requireNewCalls(t, map[string]int{"hosting.instance.create": 1, "hosting.instance.find_by_resource_key": 1,
		"storage.object.get": 1, "game.restore": 1, "execution.unit.start": 1})
	c.requireRestoredReady(t, woken)
}

// TestReferenceControllerRepeatsAnInterruptedLostWakeLookup also stops the
// restarted controller while it looks for the lost VM. The next start repeats
// the lookup and finishes the wake on the one VM.
func TestReferenceControllerRepeatsAnInterruptedLostWakeLookup(t *testing.T) {
	c := openColdReference(t)
	const lookup = "hosting.instance.find_by_resource_key"
	interrupted := c.interrupt(t, c.controller, "hosting.instance.create", c.wake(c.backup.OperationID))
	for _, marker := range []string{referenceHeldApplied, referenceHeldReleased} {
		if err := os.Remove(filepath.Join(c.f.dir, marker)); err != nil {
			t.Fatal(err)
		}
	}
	if err := referenceWriteJSON(filepath.Join(c.f.dir, referenceHoldReply), lookup); err != nil {
		t.Fatal(err)
	}
	c.controller = c.start(t)
	if _, err := pollReferenceMarker(c.ctx, filepath.Join(c.f.dir, referenceHeldApplied)); err != nil {
		t.Fatalf("wait for the held lookup: %v", err)
	}
	if err := c.controller.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(c.f.dir, referenceHoldReply)); err != nil {
		t.Fatal(err)
	}

	c.controller = c.start(t)
	woken := waitReferenceOperation(t, c.ctx, c.controller, interrupted.OperationID)
	c.requireNewCalls(t, map[string]int{"hosting.instance.create": 1, lookup: 2, "game.restore": 1, "execution.unit.start": 1})
	c.requireRestoredReady(t, woken)
}

// TestReferenceControllerWakesAgainAfterAShutdownDuringTheReadback stops the
// controller while the backup is being read. That wake ends without a VM or
// a held lock, so the same backup can be named by a new request.
func TestReferenceControllerWakesAgainAfterAShutdownDuringTheReadback(t *testing.T) {
	c := openColdReference(t)
	interrupted := c.interrupt(t, c.controller, "storage.object.get", c.wake(c.backup.OperationID))
	c.requireNewCalls(t, map[string]int{"hosting.instance.create": 0})

	c.controller = c.start(t)
	waitReferenceOperationState(t, c.ctx, c.controller, interrupted.OperationID, protocolstate.OperationFailed)
	requireReferenceServerState(t, c.controller, protocolstate.ServerDestroyed)
	again := c.wake(c.backup.OperationID)
	again.key = "cold-wake-again"
	woken := runKeyedReferenceOperation(t, c.ctx, c.controller, again)
	c.requireNewCalls(t, map[string]int{"storage.object.get": 2, "hosting.instance.create": 1, "game.restore": 1, "execution.unit.start": 1})
	c.requireRestoredReady(t, woken)
}

// TestReferenceControllerSuspendsAWakeWhenTheOptionIsTurnedOff restarts an
// interrupted wake without provision_from_backup. The operation waits for an
// operator, and no second VM is created and nothing is restored or started.
func TestReferenceControllerSuspendsAWakeWhenTheOptionIsTurnedOff(t *testing.T) {
	c := openColdReference(t)
	interrupted := c.interrupt(t, c.controller, "hosting.instance.create", c.wake(c.backup.OperationID))
	c.text = replaceReferenceConfig(t, c.text, "          provision_from_backup: true\n", "")

	c.controller = c.start(t)
	waitReferenceOperationState(t, c.ctx, c.controller, interrupted.OperationID, protocolstate.OperationNeedsOperator)
	c.requireNewCalls(t, map[string]int{"hosting.instance.create": 1, "game.restore": 0, "execution.unit.start": 0})
	assertReferenceLock(t, c.controller.Store, interrupted.OperationID)
}

// TestReferenceControllerNeverRestoresChangedStagedBytes changes the verified
// staged world while the create reply is lost. The restarted controller finds
// the one VM but neither restores the changed bytes nor starts Paper.
func TestReferenceControllerNeverRestoresChangedStagedBytes(t *testing.T) {
	c := openColdReference(t)
	interrupted := c.interrupt(t, c.controller, "hosting.instance.create", c.wake(c.backup.OperationID))
	changeStagedReferenceWorld(t, c)

	c.controller = c.start(t)
	stopped := waitReferenceOperationState(t, c.ctx, c.controller, interrupted.OperationID, protocolstate.OperationFailed)
	if code := referenceErrorCode(t, stopped); code != "core.restore.readback_unusable" {
		t.Errorf("wake stopped with %q, want core.restore.readback_unusable", code)
	}
	c.requireNewCalls(t, map[string]int{"hosting.instance.create": 1, "game.restore": 0, "execution.unit.create": 0, "execution.unit.start": 0})
	requireReferenceServerState(t, c.controller, protocolstate.ServerFailed)
	c.requireNoStagedWake(t)
}

// changeStagedReferenceWorld flips one byte of every staged file of the wake
// that holds world bytes, keeping its size.
func changeStagedReferenceWorld(t *testing.T, c *coldReference) {
	t.Helper()
	changed := 0
	for _, name := range referenceStagedOperations(t, c.f.dir) {
		if slices.Contains(c.staged, name) {
			continue
		}
		err := filepath.WalkDir(filepath.Join(c.f.dir, "backup-staging", name), func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil || len(data) == 0 || data[0] == '{' {
				return err // the JSON transfer record is left intact
			}
			data[0] ^= 1
			changed++
			return os.WriteFile(path, data, 0o600)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if changed != 1 {
		t.Fatalf("changed %d staged world files, want the one verified object", changed)
	}
}

// TestReferenceControllerFailsAWakeWhoseRestoreIsRejected ends the wake when
// the game adapter confirms that it rejected the world. Paper is never
// created and the server does not stay locked.
func TestReferenceControllerFailsAWakeWhoseRestoreIsRejected(t *testing.T) {
	c := openColdReference(t)
	if err := os.WriteFile(filepath.Join(c.f.dir, referenceRejectRestoreFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	accepted, _, err := acceptKeyedReferenceOperation(t, c.ctx, c.controller, c.wake(c.backup.OperationID))
	if err != nil {
		t.Fatal(err)
	}
	failed := waitReferenceOperationState(t, c.ctx, c.controller, accepted.Record.OperationID, protocolstate.OperationFailed)
	if code := referenceErrorCode(t, failed); code != "core.restore.rejected" {
		t.Errorf("rejected restore stopped with %q, want core.restore.rejected", code)
	}
	c.requireNewCalls(t, map[string]int{"hosting.instance.create": 1, "game.restore": 1, "execution.unit.create": 0, "execution.unit.start": 0})
	requireReferenceServerState(t, c.controller, protocolstate.ServerFailed)
	c.requireNoStagedWake(t)
}

// TestReferenceControllerKeepsAServerWakeableWithoutCapacity refuses a wake
// while other servers hold every slot. Nothing is created and the server
// stays destroyed, so the next wake succeeds once a slot is free.
func TestReferenceControllerKeepsAServerWakeableWithoutCapacity(t *testing.T) {
	c := openColdReference(t)
	occupied := occupyReferenceCapacity(t, c.controller)
	accepted, _, err := acceptKeyedReferenceOperation(t, c.ctx, c.controller, c.wake(c.backup.OperationID))
	if err != nil {
		t.Fatal(err)
	}
	failed := waitReferenceOperationState(t, c.ctx, c.controller, accepted.Record.OperationID, protocolstate.OperationFailed)
	if code := referenceErrorCode(t, failed); code != "core.capacity.unavailable" {
		t.Errorf("wake without capacity stopped with %q, want core.capacity.unavailable", code)
	}
	c.requireNewCalls(t, map[string]int{"hosting.instance.create": 0, "game.restore": 0, "execution.unit.start": 0})
	requireReferenceServerState(t, c.controller, protocolstate.ServerDestroyed)

	for _, reservation := range occupied {
		if err := c.controller.Store.ReleaseUnsentCapacityReservation(reservation.OperationID, reservation.ResourceKey); err != nil {
			t.Fatal(err)
		}
	}
	again := c.wake(c.backup.OperationID)
	again.key = "cold-wake-again"
	woken := runKeyedReferenceOperation(t, c.ctx, c.controller, again)
	c.requireNewCalls(t, map[string]int{"hosting.instance.create": 1, "game.restore": 1, "execution.unit.start": 1})
	c.requireRestoredReady(t, woken)
}

// occupyReferenceCapacity reserves slots for other servers until none is
// left in the reference capacity group.
func occupyReferenceCapacity(t *testing.T, controller *Runtime) []store.CapacityReservation {
	t.Helper()
	known, err := controller.Store.ListCapacityReservations()
	if err != nil || len(known) == 0 {
		t.Fatalf("reference capacity = %v, %v", known, err)
	}
	var occupied []store.CapacityReservation
	for _, name := range []string{"other-a", "other-b"} {
		reservation := known[0]
		request := store.CapacityReservation{ProviderAdapterID: reservation.ProviderAdapterID, OperationID: name, ServerID: name,
			EnvironmentID: reservation.EnvironmentID, CapacityGroup: reservation.CapacityGroup, Provider: reservation.Provider, ResourceKey: "key-" + name}
		if _, _, err := controller.Store.ReserveCapacity(request, 2, 2); err != nil {
			t.Fatal(err)
		}
		occupied = append(occupied, request)
	}
	return occupied
}
