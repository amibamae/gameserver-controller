package controllerruntime_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Step IDs of the server.provision workflow that a wake runs.
const (
	wakeRestoreStep   = "restore-backup"
	wakeInspectStep   = "inspect-restore"
	wakeStartStep     = "start-unit"
	wakeReadinessStep = "check-readiness"
)

// checkInvariants checks the safety invariants every trial must keep,
// whatever its scenario and outcome. It runs on the durable store and the
// scripted adapters' call records, not on the scenario's own view.
// It also runs after a scenario reported a failure, so every violated
// invariant of the trial is counted.
func (w *wakeTrial) checkInvariants() {
	if w.h == nil {
		return
	}
	calls := w.fixture.CapabilityCounts(w.t)
	server := readReferenceServer(w.t, w.h)
	records := w.wakeRecords()
	for _, invariant := range []struct {
		name  string
		check func() error
	}{
		{"no_unauthorized_destroy", func() error { return w.noNewCalls(calls, "hosting.instance.destroy") }},
		{"one_instance_per_wake", func() error { return w.atMostOneCreatePerWake(calls) }},
		{"verified_restore_before_start", func() error { return verifiedRestoresBeforeStart(records, w.backup) }},
		{"readiness_before_ready", func() error { return readyOnlyAfterReadiness(server.State, server.LastOperation, records) }},
		{"last_known_good_backup_kept", func() error { return w.backupKept(calls) }},
	} {
		if err := invariant.check(); err != nil {
			w.violate(invariant.name, "%v", err)
		}
	}
	if wokeAny(records) {
		w.check = "exact_backup_restored"
		w.fixture.AssertRestoredWorld(w.t)
		w.check = ""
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

func (w *wakeTrial) noNewCalls(calls map[string]int, capability string) error {
	if added := calls[capability] - w.before[capability]; added != 0 {
		return fmt.Errorf("%s called %d times after the approved destroy", capability, added)
	}
	return nil
}

func (w *wakeTrial) atMostOneCreatePerWake(calls map[string]int) error {
	if created := calls["hosting.instance.create"] - w.before["hosting.instance.create"]; created > len(w.ops) {
		return fmt.Errorf("%d VM creates for %d accepted wakes", created, len(w.ops))
	}
	return nil
}

// backupKept checks the backup the wake named is still a completed backup
// and that nothing deleted stored objects.
func (w *wakeTrial) backupKept(calls map[string]int) error {
	current, err := w.h.controller.Store.GetOperation(w.backup)
	if err != nil {
		return fmt.Errorf("backup %s: %w", w.backup, err)
	}
	if current.Record.Status != protocolstate.OperationSucceeded {
		return fmt.Errorf("backup %s is %s, want succeeded", w.backup, current.Record.Status)
	}
	for capability := range calls {
		if !strings.HasPrefix(capability, "storage.") || !strings.Contains(capability, "delete") {
			continue
		}
		if err := w.noNewCalls(calls, capability); err != nil {
			return err
		}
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

// readyOnlyAfterReadiness checks that a ready server was made ready by a
// wake that succeeded only after proving readiness.
func readyOnlyAfterReadiness(state protocolstate.ServerState, last string, records []store.OperationRecord) error {
	if state != protocolstate.ServerReady {
		return nil
	}
	for _, record := range records {
		if record.OperationID != last {
			continue
		}
		readiness := wakeStep(record, wakeReadinessStep)
		if record.Status != protocolstate.OperationSucceeded || readiness == nil || readiness.Status != protocolstate.StepSucceeded {
			return fmt.Errorf("server is ready by wake %s (%s) without proven readiness", last, record.Status)
		}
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
