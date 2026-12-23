package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/store"
)

var listTime = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// listFixture returns a closed store with a key and an approval in every state.
// The ID letter is a: active, b: unrevoked, c: revoked, d: expired at listTime,
// e: revoked and expired. Every approval except a is also bound.
func listFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "controller.db")
	db, err := store.OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, letter := range []string{"a", "b", "c", "d", "e"} {
		expiresAt := listTime.Add(time.Second)
		if letter >= "d" {
			expiresAt = listTime
		}
		addListed(t, db, strings.Repeat(letter, 32), expiresAt)
	}
	before := listTime.Add(-time.Minute)
	for _, letter := range []string{"b", "c", "d", "e"} {
		if _, err := db.BindDestructiveApproval(strings.Repeat(letter, 32), "op-1", before); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(revokeListed(db, "c", before), revokeListed(db, "e", before), db.Close()); err != nil {
		t.Fatal(err)
	}
	return path
}

func addListed(t *testing.T, db *store.BoltStore, id string, expiresAt time.Time) {
	t.Helper()
	createdAt := listTime.Add(-time.Hour)
	keyErr := db.CreateManagementAPIKey(store.ManagementAPIKeyRecord{ID: id, Verifier: []byte(strings.Repeat("v", 32)), ActorID: "automation",
		Audience: "controller-test", Scopes: []store.ManagementAPIScope{{Permission: "server.inspect", Environment: "staging", Resource: "server-1"}},
		CreatedAt: createdAt, ExpiresAt: expiresAt, CreatedBy: "uid-0"})
	approvalErr := db.CreateDestructiveApproval(store.DestructiveApprovalRecord{ID: id, Action: "server.destroy", ServerID: "server-1", EnvironmentID: "staging",
		PlanFingerprint: strings.Repeat("f", 64), Approver: "alex (uid 0)", CreatedAt: createdAt, ExpiresAt: expiresAt})
	if err := errors.Join(keyErr, approvalErr); err != nil {
		t.Fatal(err)
	}
}

func revokeListed(db *store.BoltStore, letter string, at time.Time) error {
	id := strings.Repeat(letter, 32)
	_, keyErr := db.RevokeManagementAPIKey(id, "uid-0", at)
	_, approvalErr := db.RevokeDestructiveApproval(id, "uid-0", at)
	return errors.Join(keyErr, approvalErr)
}

// listedStates decodes a list's output into "letter=state" words.
func listedStates(t *testing.T, output []byte, field string) string {
	t.Helper()
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(output, &decoded); err != nil {
		t.Fatalf("list output %q: %v", output, err)
	}
	var records []struct{ ID, State string }
	if err := json.Unmarshal(decoded[field], &records); err != nil {
		t.Fatalf("%s of %q: %v", field, output, err)
	}
	if string(decoded["checked_at"]) != `"2026-12-22T12:00:00Z"` {
		t.Fatalf("checked_at = %s, want the time of the check in UTC", decoded["checked_at"])
	}
	var states []string
	for _, record := range records {
		states = append(states, record.ID[:1]+"="+record.State)
	}
	return strings.Join(states, " ")
}

func TestListsShowEveryStateAndChangeNothing(t *testing.T) {
	path := listFixture(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var keys, approvals bytes.Buffer
	now := listTime.In(time.FixedZone("elsewhere", 3600))
	if err := errors.Join(listKeys(path, &keys, now), listApprovals(path, &approvals, now)); err != nil {
		t.Fatal(err)
	}
	if got, want := listedStates(t, keys.Bytes(), "api_keys"), "a=active b=active c=revoked d=expired e=revoked"; got != want {
		t.Fatalf("key states = %q, want %q", got, want)
	}
	if got, want := listedStates(t, approvals.Bytes(), "approvals"), "a=active b=bound c=revoked d=expired e=revoked"; got != want {
		t.Fatalf("approval states = %q, want %q", got, want)
	}
	// The verifier is 32 "v" bytes, which JSON would hold as base64.
	if strings.Contains(keys.String(), "verifier") || strings.Contains(keys.String(), "dnZ2") {
		t.Fatalf("key list exposes a verifier: %s", keys.String())
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("listing changed the database (read error %v)", err)
	}
}

func TestListsOfANewStoreAreEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.db")
	db, err := store.OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var keys, approvals bytes.Buffer
	if err := errors.Join(listKeys(path, &keys, listTime), listApprovals(path, &approvals, listTime)); err != nil {
		t.Fatal(err)
	}
	const checked = "{\n  \"checked_at\": \"2026-12-22T12:00:00Z\",\n"
	if want := checked + "  \"api_keys\": []\n}\n"; keys.String() != want {
		t.Fatalf("empty key list = %q, want %q", keys.String(), want)
	}
	if want := checked + "  \"approvals\": []\n}\n"; approvals.String() != want {
		t.Fatalf("empty approval list = %q, want %q", approvals.String(), want)
	}
}

func TestListsReportAnUnavailableStoreWithoutOutput(t *testing.T) {
	path := listFixture(t)
	running, err := store.OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	const want = "open read-only operation store: timeout"
	var output bytes.Buffer
	for _, err := range []error{listKeys(path, &output, listTime), listApprovals(path, &output, listTime)} {
		if err == nil || err.Error() != want || output.Len() != 0 {
			t.Fatalf("list while a controller runs = %q, %v, want %q", output.String(), err, want)
		}
	}
}
