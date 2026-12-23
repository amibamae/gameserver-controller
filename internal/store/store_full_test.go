package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	bolterrors "go.etcd.io/bbolt/errors"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// largeValue needs more contiguous pages than a new store has free, so
// writing it makes the bbolt file grow.
func largeValue() json.RawMessage {
	return json.RawMessage(`{"plan":"` + strings.Repeat("x", 256*1024) + `"}`)
}

// fill stops the store's file from growing, as a full disk would, until the
// returned function is called.
func fill(s *BoltStore) (free func()) {
	s.db.MaxSize = 1
	return func() { s.db.MaxSize = 0 }
}

// TestAcceptOperationOnAFullStoreRecordsNothing refuses an acceptance whose
// write needs more space. No part of it may remain, so the same request is
// accepted as new once there is space.
func TestAcceptOperationOnAFullStoreRecordsNothing(t *testing.T) {
	s := openTestStore(t)
	record := testOperation("operation-full")
	record.RequestFingerprint = "sha256:" + strings.Repeat("d", 64)
	record.RequestSnapshot.Parameters = largeValue()
	proof := proofOf("v1", verifier("v1", 1, 2))

	free := fill(s)
	if _, _, err := s.AcceptOperation(record, proof, []string{"scope-full"}); !errors.Is(err, bolterrors.ErrMaxSizeReached) {
		t.Fatalf("AcceptOperation on a full store = %v, want %v", err, bolterrors.ErrMaxSizeReached)
	}
	if _, err := s.GetOperation(record.OperationID); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetOperation after the refusal = %v, want %v", err, ErrNotFound)
	}
	if locks, err := s.ListResourceLocks(); err != nil || len(locks) != 0 {
		t.Errorf("locks after the refusal = %v (%v), want none", locks, err)
	}

	free()
	accepted, replayed, err := s.AcceptOperation(record, proof, []string{"scope-full"})
	if err != nil || replayed || accepted.Record.OperationID != record.OperationID {
		t.Fatalf("AcceptOperation with space = %s, replayed %t (%v), want a new %s", accepted.Record.OperationID, replayed, err, record.OperationID)
	}
}

// TestUpdateOperationOnAFullStoreKeepsTheOldRecord refuses an update whose
// write needs more space. The record keeps its revision, so the same update
// succeeds once there is space.
func TestUpdateOperationOnAFullStoreKeepsTheOldRecord(t *testing.T) {
	s := openTestStore(t)
	record := testOperation("operation-full")
	record.RequestFingerprint = "sha256:" + strings.Repeat("d", 64)
	accepted, _, err := s.AcceptOperation(record, proofOf("v1", verifier("v1", 1, 2)), nil)
	if err != nil {
		t.Fatal(err)
	}
	next := accepted.Record
	next.Status = protocolstate.OperationRunning
	next.Error = largeValue()

	free := fill(s)
	if _, err := s.UpdateOperation(accepted.Revision, next); !errors.Is(err, bolterrors.ErrMaxSizeReached) {
		t.Fatalf("UpdateOperation on a full store = %v, want %v", err, bolterrors.ErrMaxSizeReached)
	}
	kept, err := s.GetOperation(record.OperationID)
	if err != nil || !reflect.DeepEqual(kept, accepted) {
		t.Fatalf("record after the refusal changed (%v): revision %d, status %s", err, kept.Revision, kept.Record.Status)
	}

	free()
	if updated, err := s.UpdateOperation(accepted.Revision, next); err != nil || updated.Revision != accepted.Revision+1 {
		t.Fatalf("UpdateOperation with space = revision %d (%v), want %d", updated.Revision, err, accepted.Revision+1)
	}
}
