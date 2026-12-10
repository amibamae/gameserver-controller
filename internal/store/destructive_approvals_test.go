package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var approvalTestTime = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func testApprovalRecord() DestructiveApprovalRecord {
	return DestructiveApprovalRecord{
		ID: strings.Repeat("a", 32), Action: "server.destroy", ServerID: "server-1", EnvironmentID: "staging",
		PlanFingerprint: strings.Repeat("b", 64), DataGenerationID: "gen-1", Approver: "operator",
		CreatedAt: approvalTestTime, ExpiresAt: approvalTestTime.Add(time.Hour),
	}
}

func openApprovalStore(t *testing.T) *BoltStore {
	t.Helper()
	database, err := OpenBolt(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	return database
}

func TestDestructiveApprovalCreateRejectsInvalidRecords(t *testing.T) {
	bound := approvalTestTime
	tests := map[string]func(*DestructiveApprovalRecord){
		"malformed id":        func(r *DestructiveApprovalRecord) { r.ID = "approval-1" },
		"unknown action":      func(r *DestructiveApprovalRecord) { r.Action = "server.stop" },
		"empty server":        func(r *DestructiveApprovalRecord) { r.ServerID = " " },
		"empty environment":   func(r *DestructiveApprovalRecord) { r.EnvironmentID = "" },
		"short fingerprint":   func(r *DestructiveApprovalRecord) { r.PlanFingerprint = "abc" },
		"empty approver":      func(r *DestructiveApprovalRecord) { r.Approver = "" },
		"no creation time":    func(r *DestructiveApprovalRecord) { r.CreatedAt = time.Time{} },
		"expiry not after":    func(r *DestructiveApprovalRecord) { r.ExpiresAt = r.CreatedAt },
		"long generation":     func(r *DestructiveApprovalRecord) { r.DataGenerationID = strings.Repeat("g", 201) },
		"created bound":       func(r *DestructiveApprovalRecord) { r.BoundOperationID = "op-1" },
		"created with bound":  func(r *DestructiveApprovalRecord) { r.BoundAt = &bound },
		"created revoked":     func(r *DestructiveApprovalRecord) { r.RevokedAt = &bound },
		"approver over limit": func(r *DestructiveApprovalRecord) { r.Approver = strings.Repeat("o", 201) },
	}
	database := openApprovalStore(t)
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			record := testApprovalRecord()
			mutate(&record)
			if err := database.CreateDestructiveApproval(record); !errors.Is(err, ErrApprovalInvalid) {
				t.Fatalf("CreateDestructiveApproval = %v, want %v", err, ErrApprovalInvalid)
			}
		})
	}
	if _, err := database.GetDestructiveApproval(strings.Repeat("a", 32)); !errors.Is(err, ErrApprovalNotFound) {
		t.Fatalf("an invalid record was stored: %v", err)
	}
}

func TestDestructiveApprovalBindsOnceAndSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	database, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	record := testApprovalRecord()
	if err := database.CreateDestructiveApproval(record); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateDestructiveApproval(record); !errors.Is(err, ErrApprovalExists) {
		t.Fatalf("second create = %v, want %v", err, ErrApprovalExists)
	}
	bound, err := database.BindDestructiveApproval(record.ID, "op-1", approvalTestTime.Add(time.Minute))
	if err != nil || bound.BoundOperationID != "op-1" || bound.BoundAt == nil || !bound.BoundAt.Equal(approvalTestTime.Add(time.Minute)) {
		t.Fatalf("first bind = %+v, %v", bound, err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	})
	again, err := reopened.BindDestructiveApproval(record.ID, "op-1", approvalTestTime.Add(2*time.Minute))
	if err != nil || !again.BoundAt.Equal(approvalTestTime.Add(time.Minute)) {
		t.Fatalf("rebinding the same operation after reopen = %+v, %v; want the original binding", again, err)
	}
	if _, err := reopened.BindDestructiveApproval(record.ID, "op-2", approvalTestTime.Add(2*time.Minute)); !errors.Is(err, ErrApprovalBoundToOther) {
		t.Fatalf("binding another operation = %v, want %v", err, ErrApprovalBoundToOther)
	}
	stored, err := reopened.GetDestructiveApproval(record.ID)
	if err != nil || stored.BoundOperationID != "op-1" {
		t.Fatalf("stored approval after refused bind = %+v, %v", stored, err)
	}
}

func TestDestructiveApprovalBindRefusesExpiredRevokedAndMissing(t *testing.T) {
	database := openApprovalStore(t)
	record := testApprovalRecord()
	if err := database.CreateDestructiveApproval(record); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindDestructiveApproval(record.ID, "op-1", record.ExpiresAt); !errors.Is(err, ErrApprovalExpired) {
		t.Fatalf("bind at expiry = %v, want %v", err, ErrApprovalExpired)
	}
	if _, err := database.BindDestructiveApproval(strings.Repeat("c", 32), "op-1", approvalTestTime); !errors.Is(err, ErrApprovalNotFound) {
		t.Fatalf("bind of a missing approval = %v, want %v", err, ErrApprovalNotFound)
	}
	for name, call := range map[string]func() error{
		"malformed id": func() error { _, err := database.BindDestructiveApproval("x", "op-1", approvalTestTime); return err },
		"no operation": func() error { _, err := database.BindDestructiveApproval(record.ID, " ", approvalTestTime); return err },
		"zero time":    func() error { _, err := database.BindDestructiveApproval(record.ID, "op-1", time.Time{}); return err },
		"no revoker": func() error {
			_, err := database.RevokeDestructiveApproval(record.ID, "", approvalTestTime)
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrApprovalInvalid) {
			t.Fatalf("%s = %v, want %v", name, err, ErrApprovalInvalid)
		}
	}

	revoked, err := database.RevokeDestructiveApproval(record.ID, "security", approvalTestTime)
	if err != nil || revoked.RevokedBy != "security" || revoked.RevokedAt == nil {
		t.Fatalf("revoke = %+v, %v", revoked, err)
	}
	again, err := database.RevokeDestructiveApproval(record.ID, "someone-else", approvalTestTime.Add(time.Minute))
	if err != nil || again.RevokedBy != "security" || !again.RevokedAt.Equal(approvalTestTime) {
		t.Fatalf("second revoke = %+v, %v; want the first revocation kept", again, err)
	}
	if _, err := database.BindDestructiveApproval(record.ID, "op-1", approvalTestTime); !errors.Is(err, ErrApprovalRevoked) {
		t.Fatalf("bind after revoke = %v, want %v", err, ErrApprovalRevoked)
	}
}

func TestDestructiveApprovalErrorMessages(t *testing.T) {
	for err, want := range map[error]string{
		ErrApprovalNotFound:     "destructive approval not found",
		ErrApprovalExists:       "destructive approval already exists",
		ErrApprovalInvalid:      "invalid destructive approval record",
		ErrApprovalRevoked:      "destructive approval revoked",
		ErrApprovalExpired:      "destructive approval expired",
		ErrApprovalBoundToOther: "destructive approval is bound to another operation",
	} {
		if err.Error() != want {
			t.Fatalf("error = %q, want %q", err.Error(), want)
		}
	}
}
