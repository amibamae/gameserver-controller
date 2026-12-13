package controllerruntime

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestReadStagingAttachmentStatusUsesRecordedEvidenceOffline(t *testing.T) {
	value, request := stagingAttachmentFixture(t)
	plan := stagingStatusFixturePlan(t, value, request)
	seedStagingAttachmentStore(t, plan)
	stamp := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	saveStagingStatusFixture(t, plan, stamp)
	before, err := os.ReadFile(plan.dbPath)
	if err != nil {
		t.Fatal(err)
	}

	// The status is historical. It should still work with an unavailable
	// release manifest and return the recorded VM rather than today's pin.
	value.Controller.ReleaseManifest.Path = filepath.Join(t.TempDir(), "missing.json")
	value.Servers[0].StagingAttachment.VMID++
	status, err := ReadStagingAttachmentStatus(value, request.ConfigPath, request.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	assertRecordedStatus(t, status, plan, stamp)

	after, err := os.ReadFile(plan.dbPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("status modified the staging database: %v", err)
	}
}

func TestReadStagingAttachmentStatusRefusesMissingEvidence(t *testing.T) {
	value, request := stagingAttachmentFixture(t)
	plan := stagingStatusFixturePlan(t, value, request)
	_, err := ReadStagingAttachmentStatus(value, request.ConfigPath, request.ServerID)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("status for missing database = %v", err)
	}
	if _, err := os.Stat(plan.dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("status created the missing database: %v", err)
	}
	seedStagingAttachmentStore(t, plan)
	_, err = ReadStagingAttachmentStatus(value, request.ConfigPath, request.ServerID)
	if !errors.Is(err, store.ErrStagingAttachmentNotFound) {
		t.Fatalf("status without recorded evidence = %v", err)
	}
}

func stagingStatusFixturePlan(t *testing.T, value config.Config, request StagingAttachmentRequest) stagingAttachmentPlan {
	t.Helper()
	plan, err := prepareStagingAttachment(value, request)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func saveStagingStatusFixture(t *testing.T, plan stagingAttachmentPlan, verifiedAt time.Time) {
	t.Helper()
	db, err := store.OpenBoltForStagingAttachment(plan.dbPath, plan.evidence.EnvironmentID)
	if err != nil {
		t.Fatal(err)
	}
	evidence := plan.evidence
	evidence.VerifiedAt = verifiedAt
	_, err = db.RecordStagingAttachment(evidence)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
}

func assertRecordedStatus(t *testing.T, status StagingAttachmentStatus, plan stagingAttachmentPlan, stamp time.Time) {
	t.Helper()
	if status.Status != "recorded" || status.VMID != plan.evidence.VMID || status.UnitID != plan.evidence.UnitID {
		t.Fatalf("status did not return the persisted VM and unit: %+v", status)
	}
	if status.ReleaseDescriptionSHA256 != plan.evidence.ReleaseDescriptionSHA256 || status.DatabasePath != plan.dbPath {
		t.Fatalf("status did not return the persisted release digest and database path: %+v", status)
	}
	if status.VerifiedAt == nil || !status.VerifiedAt.Equal(stamp) || status.Confirmation != "" {
		t.Fatalf("status refreshed the observation or issued a confirmation: %+v", status)
	}
}
