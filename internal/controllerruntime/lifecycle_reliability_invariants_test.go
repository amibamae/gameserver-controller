package controllerruntime_test

import (
	"encoding/json"
	"fmt"
	"time"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Step IDs of the server.provision workflow that a wake runs.
const (
	wakeCreateStep    = "create-instance"
	wakeRestoreStep   = "restore-backup"
	wakeInspectStep   = "inspect-restore"
	wakeStartStep     = "start-unit"
	wakeReadinessStep = "check-readiness"
)

// invariantsNotChecked is reported for a failed trial whose state could not
// be read, so a missing violation is never mistaken for a kept invariant.
const invariantsNotChecked = "invariants_not_checked"

type trialInvariant struct {
	name  string
	check func() error
}

// checkInvariants checks the safety invariants every trial must keep,
// whatever its scenario and outcome. It runs on the durable store and the
// scripted adapters' records, not on the scenario's own view. It also runs
// after a scenario failed or stopped early, so every violated invariant of
// the trial is counted.
func (w *wakeTrial) checkInvariants() {
	if !w.opened {
		if w.t.Failed() {
			w.note(invariantsNotChecked)
		}
		return
	}
	var calls map[string]int
	var stored string
	w.during(invariantsNotChecked, func() {
		calls = w.fixture.CapabilityCounts(w.t)
		stored = w.fixture.StoredBackup(w.t)
	})
	w.checkEach(
		trialInvariant{"no_unauthorized_destroy", func() error { return w.noNewDestroy(calls) }},
		trialInvariant{"last_known_good_backup_kept", func() error { return w.storedBackupKept(stored) }},
	)
	if w.h.controller == nil {
		w.violate(invariantsNotChecked, "the trial ended without a running controller")
		return
	}
	// Read the calls before the records: a step is recorded as started
	// before its call is made.
	var records []store.OperationRecord
	var last store.OperationRecord
	var state protocolstate.ServerState
	w.during(invariantsNotChecked, func() {
		records = w.wakeRecords()
		state, last = w.lastServerOperation()
	})
	created := calls["hosting.instance.create"] - w.before["hosting.instance.create"]
	w.checkEach(
		trialInvariant{"one_instance_per_wake", func() error { return oneCreatePerWake(created, records) }},
		trialInvariant{"verified_restore_before_start", func() error { return verifiedRestoresBeforeStart(records, w.backup) }},
		trialInvariant{"readiness_before_ready", func() error { return readyOnlyAfterReadiness(state, last) }},
		trialInvariant{"last_known_good_backup_kept", w.backupStillSucceeded},
	)
	if wokeAny(records) {
		w.during("exact_backup_restored", func() { w.fixture.AssertRestoredWorld(w.t) })
	}
}

func (w *wakeTrial) checkEach(invariants ...trialInvariant) {
	for _, invariant := range invariants {
		if err := invariant.check(); err != nil {
			w.violate(invariant.name, "%v", err)
		}
	}
}

func (w *wakeTrial) wakeRecords() []store.OperationRecord {
	records := make([]store.OperationRecord, 0, len(w.ops))
	for _, id := range w.ops {
		current, err := w.h.controller.Store.GetOperation(id)
		if err != nil {
			w.t.Fatal(err)
		}
		records = append(records, current.Record)
	}
	return records
}

// lastServerOperation returns the server's state and the operation that last
// changed it, whichever type it has.
func (w *wakeTrial) lastServerOperation() (protocolstate.ServerState, store.OperationRecord) {
	server, err := w.h.controller.Store.GetLogicalServer(runtime.ManagementReferenceEnvironment, runtime.ManagementReferenceServer)
	if err != nil {
		w.t.Fatal(err)
	}
	last, err := w.h.controller.Store.GetOperation(server.Record.LastOperationID)
	if err != nil {
		w.t.Fatal(err)
	}
	return server.Record.LifecycleState, last.Record
}

func (w *wakeTrial) noNewDestroy(calls map[string]int) error {
	if added := calls["hosting.instance.destroy"] - w.before["hosting.instance.destroy"]; added != 0 {
		return fmt.Errorf("hosting.instance.destroy called %d times after the approved destroy", added)
	}
	return nil
}

// oneCreatePerWake checks that the provider got at most one VM create for
// each wake that reached its create step. A wake that ended before it allows
// none.
func oneCreatePerWake(created int, records []store.OperationRecord) error {
	allowed := 0
	for _, record := range records {
		if create := wakeStep(record, wakeCreateStep); create != nil && create.StartedAt != nil {
			allowed++
		}
	}
	if created > allowed {
		return fmt.Errorf("%d VM creates for %d wakes that reached the create step", created, allowed)
	}
	return nil
}

// storedBackupKept checks that the stored object and its version are still
// the ones the trial woke from.
func (w *wakeTrial) storedBackupKept(stored string) error {
	if stored != w.stored {
		return fmt.Errorf("stored backup changed from %s to %s", w.stored, stored)
	}
	return nil
}

// backupStillSucceeded checks that the backup the wake named is still
// recorded as a completed backup.
func (w *wakeTrial) backupStillSucceeded() error {
	current, err := w.h.controller.Store.GetOperation(w.backup)
	if err != nil {
		return fmt.Errorf("backup %s: %w", w.backup, err)
	}
	if current.Record.Status != protocolstate.OperationSucceeded {
		return fmt.Errorf("backup %s is %s, want succeeded", w.backup, current.Record.Status)
	}
	return nil
}

// verifiedRestoresBeforeStart checks that no wake started the game before
// it restored the named backup and inspected the restored data.
func verifiedRestoresBeforeStart(records []store.OperationRecord, backup string) error {
	for _, record := range records {
		start := wakeStep(record, wakeStartStep)
		if start == nil || start.StartedAt == nil {
			continue
		}
		restore, inspect := wakeStep(record, wakeRestoreStep), wakeStep(record, wakeInspectStep)
		if inspect == nil || !succeededBy(restore, inspect.StartedAt) || !succeededBy(inspect, start.StartedAt) {
			return fmt.Errorf("wake %s started the game before a verified restore", record.OperationID)
		}
		if named := inspectedBackup(inspect); named != backup {
			return fmt.Errorf("wake %s inspected backup %q, want %q", record.OperationID, named, backup)
		}
	}
	return nil
}

// readyOnlyAfterReadiness checks that a ready server was made ready by an
// operation, a wake or a later start, that succeeded with proven readiness.
func readyOnlyAfterReadiness(state protocolstate.ServerState, last store.OperationRecord) error {
	if state != protocolstate.ServerReady {
		return nil
	}
	readiness := wakeStep(last, wakeReadinessStep)
	if last.Status != protocolstate.OperationSucceeded || readiness == nil || readiness.Status != protocolstate.StepSucceeded {
		return fmt.Errorf("server is ready by %s %s (%s) without proven readiness", last.OperationType, last.OperationID, last.Status)
	}
	return nil
}

func wokeAny(records []store.OperationRecord) bool {
	for _, record := range records {
		if record.Status == protocolstate.OperationSucceeded {
			return true
		}
	}
	return false
}

func wakeStep(record store.OperationRecord, id string) *store.OperationStep {
	for i := range record.Steps {
		if record.Steps[i].StepID == id {
			return &record.Steps[i]
		}
	}
	return nil
}

// succeededBy reports whether step succeeded and completed no later than at.
func succeededBy(step *store.OperationStep, at *time.Time) bool {
	if step == nil || step.Status != protocolstate.StepSucceeded || step.CompletedAt == nil {
		return false
	}
	return at != nil && !step.CompletedAt.After(*at)
}

func inspectedBackup(step *store.OperationStep) string {
	var input struct {
		BackupID string `json:"backup_id"`
	}
	raw := step.ResolvedInput
	if len(raw) == 0 {
		raw = step.Input
	}
	if json.Unmarshal(raw, &input) != nil {
		return ""
	}
	return input.BackupID
}
