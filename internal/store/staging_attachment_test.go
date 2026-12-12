package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

func attachmentFixture(serverID string) StagingAttachment {
	return StagingAttachment{
		ServerID: serverID, EnvironmentID: "staging", Endpoint: "https://proxmox.example:8006",
		Node: "node-1", VMID: 105, VMName: "staging-paper", HostingAdapterID: "hosting.proxmox",
		StorageProfile: "storage.staging", ExecutionAdapterID: "execution.systemd",
		GameAdapterID: "game.paper", UnitID: "paper.service", ReleaseID: "paper-test-1",
		ReleaseDescriptionSHA256: strings.Repeat("a", 64),
		VerifiedAt:               time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
	}
}

func attachmentServer(evidence StagingAttachment) StoredLogicalServer {
	at := evidence.VerifiedAt.Add(-time.Hour)
	return StoredLogicalServer{Revision: 1, Record: LogicalServer{
		ServerID: evidence.ServerID, EnvironmentID: evidence.EnvironmentID, DisplayName: "Paper rehearsal",
		HostingProfile: evidence.HostingAdapterID, StorageProfile: evidence.StorageProfile,
		ExecutionAdapterID: evidence.ExecutionAdapterID, GameAdapterID: evidence.GameAdapterID,
		ExecutionProfile: "paper-default", ReleaseChannel: "staging", Definition: json.RawMessage("{}"),
		LifecycleState: protocolstate.ServerUnprovisioned, DataGenerationStatus: "unknown",
		LastOperationID: "definition-operation", CreatedAt: at, UpdatedAt: at,
	}}
}

func putAttachmentServer(t *testing.T, s *BoltStore, server StoredLogicalServer) {
	t.Helper()
	if err := s.db.Update(func(tx *bolt.Tx) error {
		return putLogicalServer(tx, logicalServerKey(server.Record.EnvironmentID, server.Record.ServerID), server)
	}); err != nil {
		t.Fatal(err)
	}
}

func attachmentError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func attachmentAbsent(t *testing.T, s *BoltStore, evidence StagingAttachment) {
	t.Helper()
	got, err := s.GetStagingAttachment(evidence.EnvironmentID, evidence.ServerID)
	attachmentError(t, err, "staging attachment not found")
	if got != (StagingAttachment{}) {
		t.Fatalf("missing lookup returned evidence %#v", got)
	}
}

func TestStagingAttachmentPersistsAndReplaysWithoutChangingLogicalServer(t *testing.T) {
	const id = "server-1"
	s := openTestStore(t)
	evidence := attachmentFixture(id)
	server := attachmentServer(evidence)
	putAttachmentServer(t, s, server)
	attachmentAbsent(t, s, evidence)
	if err := s.CheckStagingAttachment(evidence); err != nil {
		t.Fatal(err)
	}
	attachmentAbsent(t, s, evidence)
	got, err := s.RecordStagingAttachment(evidence)
	if err != nil || got != evidence {
		t.Fatalf("first attachment = %#v, %v", got, err)
	}
	retry := evidence
	retry.VerifiedAt = evidence.VerifiedAt.Add(time.Hour)
	retry.Endpoint = "https://PROXMOX.EXAMPLE.:08006/api2/json/"
	got, err = s.RecordStagingAttachment(retry)
	if err != nil || got != evidence {
		t.Fatalf("replayed attachment = %#v, %v", got, err)
	}
	assertAttachmentCatalogUnchanged(t, s, server)
}

func assertAttachmentCatalogUnchanged(t *testing.T, s *BoltStore, server StoredLogicalServer) {
	t.Helper()
	current, err := s.GetLogicalServer(server.Record.EnvironmentID, server.Record.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, wantErr := json.Marshal(server)
	gotJSON, gotErr := json.Marshal(current)
	if wantErr != nil || gotErr != nil || !bytes.Equal(wantJSON, gotJSON) {
		t.Fatalf("logical server after attachment = %s (%v), want %s (%v)", gotJSON, gotErr, wantJSON, wantErr)
	}
	if operations, err := s.ListRecoverableOperations(); err != nil || len(operations) != 0 {
		t.Fatalf("attachment created operations = %v (%v)", operations, err)
	}
}

func TestStagingAttachmentRefusesReplacementAndDuplicateClusterVM(t *testing.T) {
	s := openTestStore(t)
	first := attachmentFixture("server-1")
	second := attachmentFixture("server-2")
	putAttachmentServer(t, s, attachmentServer(first))
	putAttachmentServer(t, s, attachmentServer(second))
	if _, err := s.RecordStagingAttachment(first); err != nil {
		t.Fatal(err)
	}
	replacement := first
	replacement.ReleaseDescriptionSHA256 = strings.Repeat("b", 64)
	_, err := s.RecordStagingAttachment(replacement)
	attachmentError(t, err, "staging attachment conflict: logical server already has different evidence")

	second.Node = "node-2"
	second.VMName = "different-observed-name"
	attachmentError(t, s.CheckStagingAttachment(second), "staging attachment conflict: Proxmox VM is already attached")
	_, err = s.RecordStagingAttachment(second)
	attachmentError(t, err, "staging attachment conflict: Proxmox VM is already attached")
	attachmentAbsent(t, s, second)
	got, err := s.GetStagingAttachment(first.EnvironmentID, first.ServerID)
	if err != nil || got != first {
		t.Fatalf("conflict changed durable evidence = %#v, %v", got, err)
	}

	second.VMID++
	if _, err := s.RecordStagingAttachment(second); err != nil {
		t.Fatalf("distinct VM was refused: %v", err)
	}
}

func TestStagingAttachmentConcurrentVMClaims(t *testing.T) {
	s := openTestStore(t)
	first := attachmentFixture("server-1")
	second := attachmentFixture("server-2")
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, evidence := range []StagingAttachment{first, second} {
		putAttachmentServer(t, s, attachmentServer(evidence))
		go func() {
			<-start
			_, err := s.RecordStagingAttachment(evidence)
			results <- err
		}()
	}
	close(start)
	err1, err2 := <-results, <-results
	if err1 == nil {
		attachmentError(t, err2, "staging attachment conflict: Proxmox VM is already attached")
		return
	}
	attachmentError(t, err1, "staging attachment conflict: Proxmox VM is already attached")
	if err2 != nil {
		t.Fatalf("both concurrent attachments failed: %v, %v", err1, err2)
	}
}

func TestStagingAttachmentRejectsUnsafeCatalog(t *testing.T) {
	tests := []struct {
		name    string
		change  func(*LogicalServer)
		message string
	}{
		{"missing", nil, "logical server not found"},
		{"instance", func(s *LogicalServer) { s.InstanceRef = json.RawMessage("{}") }, "staging attachment conflict: staging attachment requires an unprovisioned logical server with no instance"},
		{"network", func(s *LogicalServer) { s.NetworkProfile = "paper-route" }, "staging attachment conflict: staging attachment requires a logical server with no network profile"},
		{"hosting", func(s *LogicalServer) { s.HostingProfile = "hosting.other" }, "staging attachment conflict: staging attachment adapter profiles do not match the logical server"},
		{"storage", func(s *LogicalServer) { s.StorageProfile = "storage.other" }, "staging attachment conflict: staging attachment adapter profiles do not match the logical server"},
		{"execution", func(s *LogicalServer) { s.ExecutionAdapterID = "execution.other" }, "staging attachment conflict: staging attachment adapter profiles do not match the logical server"},
		{"game", func(s *LogicalServer) { s.GameAdapterID = "game.other" }, "staging attachment conflict: staging attachment adapter profiles do not match the logical server"},
		{"foreign", func(s *LogicalServer) { s.EnvironmentID = "different-env" }, "staging attachment conflict: staging attachment requires a single-environment store"},
		{"malformed", func(s *LogicalServer) { s.DisplayName = "" }, "corrupt operation store: invalid logical server record"},
	}
	for _, scenario := range tests {
		t.Run(scenario.name, func(t *testing.T) {
			s := openTestStore(t)
			evidence := attachmentFixture("server-1")
			if scenario.change != nil {
				server := attachmentServer(evidence)
				scenario.change(&server.Record)
				putAttachmentServer(t, s, server)
			}
			attachmentError(t, s.CheckStagingAttachment(evidence), scenario.message)
			_, err := s.RecordStagingAttachment(evidence)
			attachmentError(t, err, scenario.message)
			attachmentAbsent(t, s, evidence)
		})
	}
}

func TestStagingAttachmentRechecksServerLockAfterPreflight(t *testing.T) {
	s := openTestStore(t)
	evidence := attachmentFixture("server-1")
	putAttachmentServer(t, s, attachmentServer(evidence))
	if err := s.CheckStagingAttachment(evidence); err != nil {
		t.Fatal(err)
	}
	record, scope := serverBackupRecord("accepted-backup")
	if _, _, err := s.AcceptOperation(record, proofOf("v1", verifier("v1", 1, 2)), []string{scope}); err != nil {
		t.Fatal(err)
	}
	_, err := s.RecordStagingAttachment(evidence)
	attachmentError(t, err, "resource is locked by another operation: scope \"server/7:staging/8:server-1\" owned by operation \"accepted-backup\"")
	attachmentAbsent(t, s, evidence)
}

func TestStagingAttachmentRejectsMalformedEvidence(t *testing.T) {
	s := openTestStore(t)
	tests := []struct {
		name   string
		change func(*StagingAttachment)
	}{
		{"endpoint with credentials", func(e *StagingAttachment) { e.Endpoint = "https://user@proxmox.example" }},
		{"endpoint path", func(e *StagingAttachment) { e.Endpoint += "/api" }},
		{"endpoint query", func(e *StagingAttachment) { e.Endpoint += "?mode=readonly" }},
		{"endpoint fragment", func(e *StagingAttachment) { e.Endpoint += "#" }},
		{"endpoint protocol", func(e *StagingAttachment) { e.Endpoint = "http://proxmox.example" }},
		{"endpoint port", func(e *StagingAttachment) { e.Endpoint = "https://proxmox.example:65536" }},
		{"endpoint host", func(e *StagingAttachment) { e.Endpoint = "https://bad_host" }},
		{"endpoint parse failure", func(e *StagingAttachment) { e.Endpoint = "https://[::1" }},
		{"vm number", func(e *StagingAttachment) { e.VMID = 99 }},
		{"missing time", func(e *StagingAttachment) { e.VerifiedAt = time.Time{} }},
		{"out of range year", func(e *StagingAttachment) { e.VerifiedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }},
		{"empty unit", func(e *StagingAttachment) { e.UnitID = "" }},
		{"whitespace", func(e *StagingAttachment) { e.Node = " node-1" }},
		{"control text", func(e *StagingAttachment) { e.VMName = "paper\rtest" }},
		{"invalid UTF-8", func(e *StagingAttachment) { e.ReleaseID = "invalid\xff" }},
		{"invalid digest", func(e *StagingAttachment) { e.ReleaseDescriptionSHA256 = strings.Repeat("A", 64) }},
	}
	for _, scenario := range tests {
		t.Run(scenario.name, func(t *testing.T) {
			evidence := attachmentFixture("server-1")
			scenario.change(&evidence)
			message := "invalid operation record: invalid staging attachment evidence"
			if strings.HasPrefix(scenario.name, "endpoint") {
				message = "invalid operation record: invalid staging attachment endpoint"
			}
			attachmentError(t, s.CheckStagingAttachment(evidence), message)
			_, err := s.RecordStagingAttachment(evidence)
			attachmentError(t, err, message)
		})
	}
}

func TestStagingAttachmentOpenerReopensTheDedicatedStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.db")
	evidence := attachmentFixture("server-1")
	writeAttachmentDBFixture(t, path, attachmentServer(evidence))
	initial := readAttachmentDB(t, path)
	s, err := OpenBoltForStagingAttachment(path, evidence.EnvironmentID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CheckStagingAttachment(evidence); err != nil {
		t.Error(err)
	}
	if !bytes.Equal(readAttachmentDB(t, path), initial) {
		t.Error("opening and checking the scoped store changed its bytes")
	}
	if _, err := s.RecordStagingAttachment(evidence); err != nil {
		t.Error(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := OpenBoltReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeAttachmentDB(t, r) })
	got, err := r.GetStagingAttachment(evidence.EnvironmentID, evidence.ServerID)
	if err != nil || got != evidence {
		t.Fatalf("attachment after reopening = %#v, %v", got, err)
	}
}

func TestStagingAttachmentOpenerNeverCreatesAnInvalidStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	if _, err := OpenBoltForStagingAttachment(path, "staging"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("open missing database = %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing database was created: %v", err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := OpenBoltForStagingAttachment(path, "staging")
	attachmentError(t, err, "staging attachment store requires an existing nonempty regular file")
	if len(readAttachmentDB(t, path)) != 0 {
		t.Fatal("empty store was initialized")
	}
	_, err = OpenBoltForStagingAttachment(filepath.Dir(path), "staging")
	attachmentError(t, err, "staging attachment store requires an existing nonempty regular file")
	_, err = OpenBoltForStagingAttachment(path, "")
	attachmentError(t, err, "invalid operation record: invalid staging attachment environment")
}

func TestStagingAttachmentOpenerLeavesRejectedDatabaseBytesUntouched(t *testing.T) {
	const scopeError = "staging attachment conflict: staging attachment requires a single-environment store"
	for _, scenario := range []struct {
		name    string
		message string
	}{
		{"mixed", scopeError},
		{"foreign", scopeError},
		{"legacy", "read-only operation store requires schema version " + databaseSchema},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "controller.db")
			staging := attachmentServer(attachmentFixture("server-1"))
			foreign := attachmentServer(attachmentFixture("server-2"))
			foreign.Record.EnvironmentID = "different-env"
			switch scenario.name {
			case "mixed":
				writeAttachmentDBFixture(t, path, staging, foreign)
			case "foreign":
				writeAttachmentDBFixture(t, path, foreign)
			case "legacy":
				writeAttachmentDBFixture(t, path, staging)
				writeAttachmentLegacySchema(t, path)
			}
			before := readAttachmentDB(t, path)
			_, err := OpenBoltForStagingAttachment(path, "staging")
			attachmentError(t, err, scenario.message)
			if !bytes.Equal(readAttachmentDB(t, path), before) {
				t.Fatal("rejected database changed")
			}
		})
	}
}

func writeAttachmentDBFixture(t *testing.T, path string, servers ...StoredLogicalServer) {
	t.Helper()
	// bbolt must not synchronize a missing freelist while opening the
	// fixture. That would write before any attachment was recorded.
	db, err := bolt.Open(path, 0o600, &bolt.Options{NoFreelistSync: true})
	if err != nil {
		t.Fatal(err)
	}
	s := &BoltStore{db: db}
	defer closeAttachmentDB(t, s)
	if err := s.db.Update(initializeSchema); err != nil {
		t.Fatal(err)
	}
	for _, server := range servers {
		putAttachmentServer(t, s, server)
	}
}

func writeAttachmentLegacySchema(t *testing.T, path string) {
	t.Helper()
	db, err := bolt.Open(path, 0o600, &bolt.Options{NoFreelistSync: true})
	if err != nil {
		t.Fatal(err)
	}
	defer closeAttachmentDB(t, &BoltStore{db: db})
	if err := db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(metadataBucket).Put(schemaKey, []byte("4"))
	}); err != nil {
		t.Fatal(err)
	}
}

func readAttachmentDB(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func closeAttachmentDB(t *testing.T, s *BoltStore) {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Errorf("close attachment DB: %v", err)
	}
}

func TestStagingAttachmentRechecksEnvironmentAfterPreflight(t *testing.T) {
	s := openTestStore(t)
	evidence := attachmentFixture("server-1")
	putAttachmentServer(t, s, attachmentServer(evidence))
	if err := s.CheckStagingAttachment(evidence); err != nil {
		t.Fatal(err)
	}
	foreign := attachmentServer(attachmentFixture("server-2"))
	foreign.Record.EnvironmentID = "different-env"
	putAttachmentServer(t, s, foreign)
	_, err := s.RecordStagingAttachment(evidence)
	attachmentError(t, err, "staging attachment conflict: staging attachment requires a single-environment store")
	attachmentAbsent(t, s, evidence)
}

func TestStagingAttachmentRejectsDifferentLifecycleState(t *testing.T) {
	s := openTestStore(t)
	evidence := attachmentFixture("server-1")
	server := attachmentServer(evidence)
	server.Record.LifecycleState = protocolstate.ServerProvisioning
	server.Record.LifecycleEvents = []LogicalServerStateEvent{{
		Sequence: 1, OperationID: server.Record.LastOperationID, ActorID: "operator",
		OperationType: "server.provision", Cause: "server.provision",
		FromState: protocolstate.ServerUnprovisioned, ToState: protocolstate.ServerProvisioning,
		OccurredAt: server.Record.CreatedAt, RequestFingerprint: "sha256:" + strings.Repeat("d", 64),
	}}
	putAttachmentServer(t, s, server)
	_, err := s.RecordStagingAttachment(evidence)
	attachmentError(t, err, "staging attachment conflict: staging attachment requires an unprovisioned logical server with no instance")
	attachmentAbsent(t, s, evidence)
}

func TestStagingAttachmentRefusesCorruptEvidence(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		message string
	}{
		{"invalid json", "corrupt operation store: invalid staging attachment evidence"},
		{"invalid fields", "corrupt operation store: invalid staging attachment evidence"},
		{"key mismatch", "corrupt operation store: staging attachment key mismatch"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			s := openTestStore(t)
			evidence := attachmentFixture("server-1")
			putAttachmentServer(t, s, attachmentServer(evidence))
			putCorruptStagingAttachment(t, s, scenario.name, evidence)
			_, err := s.GetStagingAttachment(evidence.EnvironmentID, evidence.ServerID)
			attachmentError(t, err, scenario.message)
			_, err = s.RecordStagingAttachment(evidence)
			attachmentError(t, err, scenario.message)
		})
	}
}

func putCorruptStagingAttachment(t *testing.T, s *BoltStore, scenario string, evidence StagingAttachment) {
	t.Helper()
	key := logicalServerKey(evidence.EnvironmentID, evidence.ServerID)
	if scenario == "key mismatch" {
		evidence.ServerID = "other-server"
	}
	if scenario == "invalid fields" {
		evidence.VerifiedAt = time.Time{}
	}
	data, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	if scenario == "invalid json" {
		data = []byte("{")
	}
	if err := s.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.CreateBucketIfNotExists(stagingAttachmentsBucket)
		if err != nil {
			return err
		}
		return bucket.Put(key, data)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStagingAttachmentRejectsForeignOperationWithoutCatalogEntry(t *testing.T) {
	s := openTestStore(t)
	evidence := attachmentFixture("server-1")
	putAttachmentServer(t, s, attachmentServer(evidence))
	if err := s.CheckStagingAttachment(evidence); err != nil {
		t.Fatal(err)
	}
	operation := testOperation("foreign-target")
	operation.Target.EnvironmentID = "different-env"
	if _, err := s.createOperation(operation); err != nil {
		t.Fatal(err)
	}
	_, err := s.RecordStagingAttachment(evidence)
	attachmentError(t, err, "staging attachment conflict: staging attachment requires a single-environment store")
	attachmentAbsent(t, s, evidence)
}

func TestStagingAttachmentOpenerDoesNotExpandCompactWindowsDatabase(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("bbolt extends files during writable mmap only on Windows")
	}
	path := filepath.Join(t.TempDir(), "compact.db")
	evidence := attachmentFixture("server-1")
	writeAttachmentDBFixture(t, path, attachmentServer(evidence))
	size := attachmentDBPageSize(t, path)
	before := readAttachmentDB(t, path)
	if int64(len(before)) <= size {
		t.Fatalf("database file length %d should exceed used page length %d", len(before), size)
	}
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenBoltForStagingAttachment(path, "staging"); !errors.Is(err, bolterrors.ErrMaxSizeReached) {
		t.Fatalf("open compact database = %v, want maximum size error", err)
	}
	if !bytes.Equal(readAttachmentDB(t, path), before[:size]) {
		t.Fatal("compact database changed while opening")
	}
}

func attachmentDBPageSize(t *testing.T, path string) int64 {
	t.Helper()
	store, err := OpenBoltReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeAttachmentDB(t, store)
	var size int64
	if err := store.db.View(func(tx *bolt.Tx) error {
		size = tx.Size()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return size
}
