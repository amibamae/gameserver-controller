package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func listedAPIKey(id string, createdAt time.Time) ManagementAPIKeyRecord {
	return ManagementAPIKeyRecord{
		ID: strings.Repeat(id, 32), Verifier: bytes.Repeat([]byte("v"), 32), ActorID: "automation", Audience: "controller-test",
		Scopes:    []ManagementAPIScope{{Permission: "server.inspect", Environment: "staging", Resource: "server-1"}},
		CreatedAt: createdAt, ExpiresAt: createdAt.Add(time.Hour), CreatedBy: "uid-0",
	}
}

// The approvals bucket is created by the first grant, so it is absent here.
func TestListsOfANewStoreAreEmptyNotNil(t *testing.T) {
	database := openApprovalStore(t)
	if keys, err := database.ListManagementAPIKeys(); err != nil || keys == nil || len(keys) != 0 {
		t.Fatalf("keys of a new store = %#v, %v, want an empty list", keys, err)
	}
	if approvals, err := database.ListDestructiveApprovals(); err != nil || approvals == nil || len(approvals) != 0 {
		t.Fatalf("approvals of a new store = %#v, %v, want an empty list", approvals, err)
	}
}

func TestListManagementAPIKeysReturnsEveryKeyOldestFirstWithoutItsVerifier(t *testing.T) {
	database := openApprovalStore(t)
	// The oldest key has the last ID, so ID order would be wrong.
	oldest, newest := listedAPIKey("c", approvalTestTime), listedAPIKey("a", approvalTestTime.Add(time.Minute))
	for _, key := range []ManagementAPIKeyRecord{newest, oldest} {
		if err := database.CreateManagementAPIKey(key); err != nil {
			t.Fatal(err)
		}
	}
	revokedAt := approvalTestTime.Add(2 * time.Minute)
	if _, err := database.RevokeManagementAPIKey(newest.ID, "uid-7", revokedAt); err != nil {
		t.Fatal(err)
	}
	summary := func(key ManagementAPIKeyRecord) ManagementAPIKeySummary {
		return ManagementAPIKeySummary{ID: key.ID, ActorID: key.ActorID, Audience: key.Audience, Scopes: key.Scopes,
			CreatedAt: key.CreatedAt, ExpiresAt: key.ExpiresAt, CreatedBy: key.CreatedBy}
	}
	want := []ManagementAPIKeySummary{summary(oldest), summary(newest)}
	want[1].RevokedAt, want[1].RevokedBy = &revokedAt, "uid-7"
	keys, err := database.ListManagementAPIKeys()
	if err != nil || !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys = %+v, %v, want %+v", keys, err, want)
	}
	encoded, err := json.Marshal(keys)
	if err != nil || bytes.Contains(encoded, []byte("verifier")) {
		t.Fatalf("listed keys = %s, %v, want no verifier", encoded, err)
	}
}

func TestListDestructiveApprovalsReturnsEveryApprovalOldestFirst(t *testing.T) {
	database := openApprovalStore(t)
	oldest, newest := testApprovalRecord(), testApprovalRecord()
	oldest.ID = strings.Repeat("c", 32)
	newest.CreatedAt = newest.CreatedAt.Add(time.Minute)
	for _, record := range []DestructiveApprovalRecord{newest, oldest} {
		if err := database.CreateDestructiveApproval(record); err != nil {
			t.Fatal(err)
		}
	}
	bound, err := database.BindDestructiveApproval(oldest.ID, "op-1", approvalTestTime.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	approvals, err := database.ListDestructiveApprovals()
	if want := []DestructiveApprovalRecord{bound, newest}; err != nil || !reflect.DeepEqual(approvals, want) {
		t.Fatalf("approvals = %+v, %v, want %+v", approvals, err, want)
	}
}

func TestListsRefuseAnUnreadableRecord(t *testing.T) {
	id, other := strings.Repeat("d", 32), strings.Repeat("e", 32)
	for _, value := range []string{"{", `{"id":"` + other + `"}`} {
		path := filepath.Join(t.TempDir(), "state.db")
		created, err := OpenBolt(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(created.CreateManagementAPIKey(listedAPIKey("a", approvalTestTime)), created.CreateDestructiveApproval(testApprovalRecord()), created.Close()); err != nil {
			t.Fatal(err)
		}
		storeR3RawDB(t, path, func(tx *bolt.Tx) error {
			return errors.Join(tx.Bucket(managementAPIKeysBucket).Put([]byte(id), []byte(value)),
				tx.Bucket(destructiveApprovalsBucket).Put([]byte(id), []byte(value)))
		})
		database, err := OpenBoltReadOnly(path)
		if err != nil {
			t.Fatal(err)
		}
		keys, keyErr := database.ListManagementAPIKeys()
		approvals, approvalErr := database.ListDestructiveApprovals()
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
		requireUnreadable(t, len(keys), keyErr, `corrupt operation store: decode management API key "`+id+`"`)
		requireUnreadable(t, len(approvals), approvalErr, `corrupt operation store: decode destructive approval "`+id+`"`)
	}
}

// Revocation refuses a key whose verifier cannot be decoded, so the list must
// not show it as an ordinary key.
func TestListRefusesAKeyWithAnUnreadableVerifier(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	created, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := created.Close(); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("d", 32)
	storeR3RawDB(t, path, func(tx *bolt.Tx) error {
		return tx.Bucket(managementAPIKeysBucket).Put([]byte(id), []byte(`{"id":"`+id+`","verifier":"!"}`))
	})
	database, err := OpenBoltReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	keys, err := database.ListManagementAPIKeys()
	requireUnreadable(t, len(keys), err, `corrupt operation store: decode management API key "`+id+`"`)
}

func requireUnreadable(t *testing.T, listed int, err error, want string) {
	t.Helper()
	if !errors.Is(err, ErrCorruptStore) || err.Error() != want || listed != 0 {
		t.Fatalf("list = %d records, %v, want none and %q", listed, err, want)
	}
}
