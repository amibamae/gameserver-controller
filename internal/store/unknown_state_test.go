package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// storedOperationReadError plants one stored operation, changed by mutate,
// and returns the error from reading it back.
func storedOperationReadError(t *testing.T, mutate func(*OperationRecord)) error {
	t.Helper()
	store := openTestStore(t)
	operation := testOperation("unknown-state")
	operation.IdempotencyKey = "sha256:" + strings.Repeat("e", 64)
	operation.RequestFingerprint = "sha256:" + strings.Repeat("f", 64)
	created, _, err := store.AcceptOperation(operation, proofOf("v1", verifier("v1", 1, 2)), nil)
	if err != nil {
		t.Fatal(err)
	}
	record := created.Record
	mutate(&record)
	storeR3RawPut(t, store, operationsBucket, []byte(record.OperationID), storeR3JSON(t, operationEnvelope{Revision: created.Revision, Record: record}))
	_, err = store.GetOperation(record.OperationID)
	return err
}

func TestStoredOperationWithUnknownStateIsRefusedAsUnknownState(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*OperationRecord)
		unknown bool
		message string
	}{
		{name: "unchanged record", mutate: func(*OperationRecord) {}},
		{name: "unknown operation status", mutate: func(r *OperationRecord) { r.Status = "paused" }, unknown: true,
			message: "corrupt operation store: unknown protocol state: operation or step status"},
		{name: "unknown step status", mutate: func(r *OperationRecord) { r.Steps[0].Status = "paused" }, unknown: true,
			message: "corrupt operation store: unknown protocol state: operation or step status"},
		{name: "known states, invalid record", mutate: func(r *OperationRecord) { r.ActorID = "" },
			message: "corrupt operation store: invalid stored operation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := storedOperationReadError(t, tc.mutate)
			if tc.message == "" {
				storeR3AssertErr(t, err, nil, "")
				return
			}
			storeR3AssertErr(t, err, ErrCorruptStore, tc.message)
			if errors.Is(err, ErrUnknownState) != tc.unknown {
				t.Fatalf("errors.Is(err, ErrUnknownState) = %v, want %v", !tc.unknown, tc.unknown)
			}
		})
	}
}

func TestStoredLogicalServerWithUnknownStateIsRefusedAsUnknownState(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*LogicalServer)
		unknown bool
		message string
	}{
		{name: "unknown lifecycle state", mutate: func(s *LogicalServer) { s.LifecycleState = "hibernating" }, unknown: true,
			message: "corrupt operation store: unknown protocol state: logical server lifecycle state"},
		{name: "known state, invalid record", mutate: func(s *LogicalServer) { s.DataGenerationStatus = "bogus" },
			message: "corrupt operation store: invalid logical server record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := openTestStore(t)
			stored := testLogicalServerFixture(t, store)
			tc.mutate(&stored.Record)
			storeR3RawPut(t, store, logicalServersBucket, logicalServerKey(stored.Record.EnvironmentID, stored.Record.ServerID), storeR3JSON(t, stored))
			_, getErr := store.GetLogicalServer(stored.Record.EnvironmentID, stored.Record.ServerID)
			_, listErr := store.ListLogicalServers()
			for name, err := range map[string]error{"get": getErr, "list": listErr} {
				storeR3AssertErr(t, err, ErrCorruptStore, tc.message)
				if errors.Is(err, ErrUnknownState) != tc.unknown {
					t.Fatalf("%s: errors.Is(err, ErrUnknownState) = %v, want %v", name, !tc.unknown, tc.unknown)
				}
			}
		})
	}
}

func TestKnownRecordStates(t *testing.T) {
	record := testOperation("states")
	if !knownRecordStates(record) {
		t.Fatal("a pending operation was reported as having an unknown state")
	}
	record.Steps = append(record.Steps, OperationStep{Status: protocolstate.StepStatus("paused")})
	if knownRecordStates(record) {
		t.Fatal("an unknown step status was not reported")
	}
}
