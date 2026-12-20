package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

func TestRecoveryCommandValidationOrder(t *testing.T) {
	const decision = "--operation op-1 --step create-instance --operator alex --evidence checked"
	tests := []struct {
		name, args string
		isRoot     bool
		want       string
	}{
		{name: "no subcommand", args: "", want: "invalid command"},
		{name: "unknown subcommand", args: "abandon --database db --operation op-1", want: "invalid command"},
		{name: "no database", args: "show --operation op-1", want: "--database must name the existing controller database"},
		{name: "extra argument", args: "show --database db --operation op-1 extra", want: "--database must name the existing controller database"},
		{name: "show without operation", args: "show --database db", want: "show accepts only --database and --operation"},
		{name: "show with a decision", args: "show --database db " + decision, want: "show accepts only --database and --operation"},
		{name: "show with an execution", args: "show --database db --operation op-1 --execution-id x", want: "show accepts only --database and --operation"},
		{name: "resume without operation", args: "resume --database db --step s --operator alex --evidence checked", want: "resume requires --operation, --step, --operator and --evidence"},
		{name: "resume without evidence", args: "resume --database db --operation op-1 --step s --operator alex", want: "resume requires --operation, --step, --operator and --evidence"},
		{name: "not root", args: "resume --database db " + decision, want: "operation recovery requires local administrator privileges"},
		{name: "missing database file", args: "resume --database missing-dir/db " + decision, isRoot: true, want: "controller database directory must be an existing directory, not a symlink"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := runRecoveryCommand(strings.Fields(test.args), &stdout, &stderr, test.isRoot, 1001)
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
			if stdout.Len() != 0 {
				t.Fatalf("a refused command wrote %q", stdout.String())
			}
			if test.want == "invalid command" && !strings.Contains(stderr.String(), recoveryUsage) {
				t.Fatalf("usage not printed for an invalid command: %q", stderr.String())
			}
		})
	}
	var stdout, stderr bytes.Buffer
	if err := runRecoveryCommand([]string{"show", "--help"}, &stdout, &stderr, false, 1001); err != nil || !strings.Contains(stderr.String(), "-operation") {
		t.Fatalf("help = %v, stderr %q", err, stderr.String())
	}
	if !auditedCommands["recovery"] {
		t.Fatal("recovery changes the state database but is not audited")
	}
}

// heldProvisionStore is a real store with one operation, reported as a
// provision held at its create step. Only a full lifecycle run can accept a
// provision, so the test presents the stored operation as one.
type heldProvisionStore struct {
	*store.BoltStore
	held     store.OperationRecord
	capacity error
}

func (s heldProvisionStore) GetOperation(id string) (store.StoredOperation, error) {
	if id != s.held.OperationID {
		return store.StoredOperation{}, store.ErrNotFound
	}
	return store.StoredOperation{Record: s.held, Revision: 4}, nil
}

func (s heldProvisionStore) GetCapacityReservation(string) (store.CapacityReservation, error) {
	return store.CapacityReservation{State: store.CapacityCreateOutcomeUnknown, ResourceKey: "gsc-key"}, s.capacity
}

func (s heldProvisionStore) RecordOperatorResume(record store.OperatorResumeRecord) (store.OperatorResumeRecord, error) {
	return record, nil
}

func openHeldProvision(t *testing.T) heldProvisionStore {
	t.Helper()
	db, err := store.OpenBolt(filepath.Join(t.TempDir(), "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	step := "create-instance"
	return heldProvisionStore{BoltStore: db, held: store.OperationRecord{OperationID: "op-1", OperationType: "server.provision",
		Status: protocolstate.OperationNeedsOperator, Target: store.OperationTarget{ServerID: "server-1", EnvironmentID: "staging"},
		UpdatedAt: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC), CurrentStepID: &step, Error: json.RawMessage(`{"code":"core.reconciliation.operator_required"}`),
		Steps: []store.OperationStep{{StepID: step, CapabilityName: "hosting.instance.create", Status: protocolstate.StepOutcomeUnknown, Attempt: 1}}}}
}

func showRecovery(db heldProvisionStore, operationID string) (heldOperationOutput, error) {
	var stdout bytes.Buffer
	if err := (recoveryOptions{operationID: operationID}).show(db, &stdout); err != nil {
		return heldOperationOutput{}, err
	}
	var printed heldOperationOutput
	return printed, json.Unmarshal(stdout.Bytes(), &printed)
}

func TestRecoveryShowPrintsTheHold(t *testing.T) {
	printed, err := showRecovery(openHeldProvision(t), "op-1")
	if err != nil || printed.HeldStep == nil || printed.Capacity == nil {
		t.Fatalf("show = %+v, %v", printed, err)
	}
	step := *printed.HeldStep
	if step.StepID != "create-instance" || step.CapabilityName != "hosting.instance.create" || step.Status != protocolstate.StepOutcomeUnknown || step.Attempt != 1 {
		t.Fatalf("held step = %+v", step)
	}
	if *printed.Capacity != (heldCapacityOutput{State: store.CapacityCreateOutcomeUnknown, ResourceKey: "gsc-key"}) || len(printed.Decisions) != 0 {
		t.Fatalf("capacity = %+v, decisions %+v", *printed.Capacity, printed.Decisions)
	}
}

func TestRecoveryShowOmitsWhatDoesNotApply(t *testing.T) {
	db := openHeldProvision(t)
	db.capacity = store.ErrCapacityNotFound
	db.held.Status = protocolstate.OperationRunning
	if printed, err := showRecovery(db, "op-1"); err != nil || printed.HeldStep != nil || printed.Capacity != nil {
		t.Fatalf("show of a running operation without capacity = %+v, %v", printed, err)
	}
	db.held.Status, db.capacity = protocolstate.OperationNeedsOperator, nil
	db.held.Steps[0].Status = protocolstate.StepSucceeded
	if printed, err := showRecovery(db, "op-1"); err != nil || printed.HeldStep != nil {
		t.Fatalf("show of a hold without an unfinished step = %+v, %v", printed, err)
	}
}

func TestRecoveryShowReportsReadFailures(t *testing.T) {
	db := openHeldProvision(t)
	if _, err := showRecovery(db, "op-2"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown operation = %v, want %v", err, store.ErrNotFound)
	}
	db.capacity = store.ErrCorruptStore
	if _, err := showRecovery(db, "op-1"); !errors.Is(err, store.ErrCorruptStore) {
		t.Fatalf("unreadable capacity = %v, want %v", err, store.ErrCorruptStore)
	}
}

func TestRecoveryResumeRecordsWhoDecidedAndWhy(t *testing.T) {
	db := openHeldProvision(t)
	options := recoveryOptions{operationID: "op-1", stepID: "create-instance", operator: "alex", evidence: "one VM in the provider console"}
	now := db.held.UpdatedAt.Add(time.Hour)
	var stdout bytes.Buffer
	if err := options.resume(db, &stdout, 0, now); err != nil {
		t.Fatal(err)
	}
	var printed store.OperatorResumeRecord
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
		t.Fatal(err)
	}
	want := store.OperatorResumeRecord{OperationID: "op-1", OperationType: "server.provision", ServerID: "server-1", EnvironmentID: "staging",
		StepID: "create-instance", StepAttempt: 1, HoldCode: "core.reconciliation.operator_required", HeldAt: db.held.UpdatedAt,
		Operator: "alex (uid 0)", Evidence: "one VM in the provider console", RecordedAt: now}
	if printed != want {
		t.Fatalf("printed decision = %+v, want %+v", printed, want)
	}

	stdout.Reset()
	options.executionID = "vm-1"
	if err := options.resume(db, &stdout, 0, now); !errors.Is(err, workflow.ErrResumeUnusedID) || stdout.Len() != 0 {
		t.Fatalf("refused decision = %v, printed %q", err, stdout.String())
	}
}

// TestRecoveryCommandOpensTheDatabase runs both commands against a real
// database file. The file permission check needs a Linux file system.
func TestRecoveryCommandOpensTheDatabase(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("controller-setup recovery requires Linux file permissions")
	}
	path := filepath.Join(t.TempDir(), "controller.db")
	db, err := store.OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"show", "--database", path, "--operation", "op-1"},
		{"resume", "--database", path, "--operation", "op-1", "--step", "create-instance", "--operator", "alex", "--evidence", "checked"},
	} {
		var stdout, stderr bytes.Buffer
		if err := runRecoveryCommand(args, &stdout, &stderr, true, 0); !errors.Is(err, store.ErrNotFound) || stdout.Len() != 0 {
			t.Fatalf("%s of an unknown operation = %v, printed %q; want %v", args[0], err, stdout.String(), store.ErrNotFound)
		}
	}
}

func TestDispatchRoutesRecoveryToTheRecoveryCommand(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("controller-setup refuses every mutation away from Linux")
	}
	var stdout, stderr bytes.Buffer
	err := dispatch([]string{"recovery"}, &stdout, &stderr)
	if !errors.Is(err, errInvalidRecoveryCommand) || !strings.Contains(stderr.String(), recoveryUsage) || stdout.Len() != 0 {
		t.Fatalf("dispatch recovery = %v, stdout %q, stderr %q; want the recovery usage", err, stdout.String(), stderr.String())
	}
}
