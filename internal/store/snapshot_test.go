package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// snapshotFixture returns the path of a closed store with one finished and
// one unfinished operation.
func snapshotFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "controller.db")
	source, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	finished := storeR3AcceptLocked(t, source, "finished", "snapshot/first")
	for _, status := range []protocolstate.OperationStatus{protocolstate.OperationRunning, protocolstate.OperationFailed} {
		finished = storeR3Update(t, source, finished, func(record *OperationRecord) {
			record.Status = status
			record.Error = []byte(`{"code":"core.test.failed"}`)
		})
	}
	record := testOperation("unfinished")
	record.RequestFingerprint = "sha256:" + strings.Repeat("d", 64)
	if _, _, err := source.AcceptOperation(record, proofOf("v1", verifier("v1", 3, 4)), []string{"snapshot/second"}); err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeSnapshotFile(t *testing.T, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snapshot.db")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSnapshotHoldsTheWholeStoreAndLeavesTheSourceUnchanged(t *testing.T) {
	path := snapshotFixture(t)
	before := readOnlyFixtureBytes(t, path)
	var copied bytes.Buffer
	if err := WriteSnapshot(path, &copied); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(readOnlyFixtureBytes(t, path), before) {
		t.Fatal("taking a snapshot changed the source database")
	}
	snapshot := writeSnapshotFile(t, copied.Bytes())
	contents, err := InspectSnapshot(snapshot)
	if want := (SnapshotContents{SchemaVersion: databaseSchema, Operations: 2, UnfinishedOperations: 1}); err != nil || contents != want {
		t.Fatalf("snapshot contents = %+v, %v, want %+v", contents, err, want)
	}

	// A controller that opens the restored copy still holds the lock.
	restored, err := OpenBolt(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	next := testOperation("next")
	next.RequestFingerprint = "sha256:" + strings.Repeat("f", 64)
	_, _, err = restored.AcceptOperation(next, proofOf("v1", verifier("v1", 5, 6)), []string{"snapshot/second"})
	if !errors.Is(err, ErrResourceConflict) {
		t.Fatalf("operation on a resource locked in the snapshot = %v, want %v", err, ErrResourceConflict)
	}
}

func TestSnapshotRefusesAStoreInUse(t *testing.T) {
	path := snapshotFixture(t)
	running, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	var copied bytes.Buffer
	if err := WriteSnapshot(path, &copied); !errors.Is(err, ErrStoreInUse) || copied.Len() != 0 {
		t.Fatalf("snapshot of an open store = %v with %d bytes, want %v and none", err, copied.Len(), ErrStoreInUse)
	}
}

type refusingWriter struct{ err error }

func (w refusingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestSnapshotReportsOpenAndWriteFailures(t *testing.T) {
	err := WriteSnapshot(snapshotFixture(t), refusingWriter{errors.New("no space left")})
	if err == nil || err.Error() != "copy operation store: meta 0 copy: no space left" {
		t.Fatalf("snapshot to a full disk = %v", err)
	}
	missing := filepath.Join(t.TempDir(), "missing.db")
	if err := WriteSnapshot(missing, &bytes.Buffer{}); !errors.Is(err, os.ErrNotExist) || !strings.HasPrefix(err.Error(), "open read-only operation store: ") {
		t.Fatalf("snapshot of a missing store = %v", err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused snapshot created the store: %v", err)
	}
}

func TestInspectSnapshotRefusesDamage(t *testing.T) {
	healthy := readOnlyFixtureBytes(t, snapshotFixture(t))
	pageSize := os.Getpagesize()
	for name, damage := range map[string]func([]byte) []byte{
		"overwritten data pages": func(content []byte) []byte {
			for i := 2 * pageSize; i < len(content); i++ {
				content[i] = 0xff
			}
			return content
		},
		"cleared data pages": func(content []byte) []byte {
			clear(content[2*pageSize:])
			return content
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := writeSnapshotFile(t, damage(bytes.Clone(healthy)))
			if contents, err := InspectSnapshot(path); !errors.Is(err, ErrCorruptStore) || contents != (SnapshotContents{}) {
				t.Fatalf("damaged snapshot = %+v, %v, want %v", contents, err, ErrCorruptStore)
			}
			// The handle must be closed, or Windows cannot remove the file.
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestInspectSnapshotFindsDamageOutsideTheOperations damages one page of the
// API key bucket, which only the page check reads.
func TestInspectSnapshotFindsDamageOutsideTheOperations(t *testing.T) {
	path := snapshotFixture(t)
	marker := bytes.Repeat([]byte("page-marker"), os.Getpagesize()/4)
	storeR3RawDB(t, path, func(tx *bolt.Tx) error {
		return tx.Bucket(managementAPIKeysBucket).Put([]byte("key"), marker)
	})
	if _, err := InspectSnapshot(path); err != nil {
		t.Fatalf("undamaged store = %v", err)
	}
	content := readOnlyFixtureBytes(t, path)
	offset := bytes.Index(content, marker)
	if offset < 0 {
		t.Fatal("marker not found in the database file")
	}
	header := offset - offset%os.Getpagesize()
	clear(content[header : header+16])
	if _, err := InspectSnapshot(writeSnapshotFile(t, content)); !errors.Is(err, ErrCorruptStore) {
		t.Fatalf("damaged API key page = %v, want %v", err, ErrCorruptStore)
	}
}

func TestInspectSnapshotRefusesInvalidRecords(t *testing.T) {
	for _, test := range []struct {
		name    string
		change  func(*bolt.Tx) error
		message string
	}{
		{"missing bucket", func(tx *bolt.Tx) error { return tx.DeleteBucket(locksBucket) }, `missing bucket "resource_locks"`},
		{"broken lock index", func(tx *bolt.Tx) error { return tx.Bucket(locksBucket).Delete([]byte("snapshot/second")) }, "corrupt operation store"},
		{"undecodable operation", func(tx *bolt.Tx) error { return tx.Bucket(operationsBucket).Put([]byte("bad"), []byte("{")) }, "corrupt operation store"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := snapshotFixture(t)
			storeR3RawDB(t, path, test.change)
			if _, err := InspectSnapshot(path); err == nil || !strings.Contains(err.Error(), test.message) {
				t.Fatalf("snapshot with a %s = %v, want %q", test.name, err, test.message)
			}
		})
	}
}

func TestOfflineViewReportsAPanicAndClosesTheStore(t *testing.T) {
	path := snapshotFixture(t)
	err := viewOffline(path, func(*bolt.Tx) error { panic("page 7 is not a leaf") })
	if !errors.Is(err, ErrCorruptStore) || err.Error() != "corrupt operation store: unreadable page: page 7 is not a leaf" {
		t.Fatalf("panic while reading = %v, want %v", err, ErrCorruptStore)
	}
	reopened, err := OpenBolt(path)
	if err != nil {
		t.Fatalf("store after a panic while reading: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
}
