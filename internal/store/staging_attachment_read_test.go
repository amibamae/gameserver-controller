package store

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"
)

func TestReadRecordedStagingAttachmentRefusesMixedStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stage.db")
	evidence := attachmentFixture("server-1")
	writeAttachmentDBFixture(t, path, attachmentServer(evidence))
	db, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close staging fixture: %v", err)
		}
	})
	if _, err := db.RecordStagingAttachment(evidence); err != nil {
		t.Fatal(err)
	}
	foreign := testOperation("foreign-target")
	foreign.Target.EnvironmentID = "different-env"
	if _, err := db.createOperation(foreign); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	before := readAttachmentDB(t, path)
	_, err = ReadRecordedStagingAttachment(path, evidence.EnvironmentID, evidence.ServerID)
	if !errors.Is(err, ErrStagingAttachmentConflict) {
		t.Fatalf("status for mixed store = %v", err)
	}
	if !bytes.Equal(before, readAttachmentDB(t, path)) {
		t.Fatal("status modified the mixed database")
	}
}
