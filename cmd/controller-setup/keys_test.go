//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestRunKeyIssueShowsTokenOnceAndRevokesOnlyAfterExactConfirmation(t *testing.T) {
	database := createExistingDatabase(t)
	var stdout, stderr bytes.Buffer
	args := []string{
		"issue", "--database", database, "--actor", "automation", "--audience", "controller-test",
		"--expires-in", "24h", "--scope", "server.inspect:staging:test-server",
	}
	if err := runKeyCommand(args, &stdout, &stderr, true, 1001); err != nil {
		t.Fatalf("issue: %v; stderr=%s", err, stderr.String())
	}
	var issued struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &issued); err != nil {
		t.Fatalf("decode issue output: %v", err)
	}
	if issued.ID == "" || !strings.HasPrefix(issued.Token, "gsc1_") {
		t.Fatalf("issue output missing key metadata or one-time token: %#v", issued)
	}
	if strings.Count(stdout.String(), issued.Token) != 1 || strings.Contains(stderr.String(), issued.Token) {
		t.Fatalf("key output invariant failed: stdout token occurrences=%d, stderr contains token=%v", strings.Count(stdout.String(), issued.Token), strings.Contains(stderr.String(), issued.Token))
	}

	stdout.Reset()
	stderr.Reset()
	if err := runKeyCommand([]string{"revoke", "--database", database, "--key-id", issued.ID}, &stdout, &stderr, true, 1001); err == nil {
		t.Fatal("revocation without exact confirmation succeeded")
	}
	if stdout.Len() != 0 {
		t.Fatalf("unconfirmed revocation produced output: %q", stdout.String())
	}
	if err := runKeyCommand([]string{"revoke", "--database", database, "--key-id", issued.ID, "--confirm-key-id", issued.ID}, &stdout, &stderr, true, 1001); err != nil {
		t.Fatalf("confirmed revoke: %v; stderr=%s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "API key revoked") || strings.Contains(stdout.String(), issued.Token) {
		t.Fatalf("unexpected revoke output: %q", stdout.String())
	}
}

func TestRunKeyCommandRequiresRootAndPrivateExistingDatabase(t *testing.T) {
	var stdout, stderr bytes.Buffer
	missing := filepath.Join(t.TempDir(), "missing.db")
	args := []string{"issue", "--database", missing, "--actor", "automation", "--audience", "controller-test", "--expires-in", "24h", "--scope", "server.inspect:staging:test-server"}
	if err := runKeyCommand(args, &stdout, &stderr, false, 1001); err == nil || !strings.Contains(err.Error(), "administrator") {
		t.Fatalf("non-root key administration was not rejected: %v", err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("command created a database before authorization: stat error=%v", err)
	}

	database := createExistingDatabase(t)
	if err := os.Chmod(database, 0o640); err != nil {
		t.Fatal(err)
	}
	databaseArgs := []string{"issue", "--database", database, "--actor", "automation", "--audience", "controller-test", "--expires-in", "24h", "--scope", "server.inspect:staging:test-server"}
	if err := runKeyCommand(databaseArgs, &stdout, &stderr, true, 0); err == nil || !strings.Contains(err.Error(), "group or world permissions") {
		t.Fatalf("database with broad permissions was accepted: %v", err)
	}
	if err := os.Remove(database); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(createExistingDatabase(t), database); err != nil {
		t.Fatal(err)
	}
	if err := runKeyCommand(databaseArgs, &stdout, &stderr, true, 0); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink database was accepted: %v", err)
	}

	sharedDirectoryDatabase := createExistingDatabase(t)
	if err := os.Chmod(filepath.Dir(sharedDirectoryDatabase), 0o777); err != nil {
		t.Fatal(err)
	}
	sharedDirectoryArgs := []string{"issue", "--database", sharedDirectoryDatabase, "--actor", "automation", "--audience", "controller-test", "--expires-in", "24h", "--scope", "server.inspect:staging:test-server"}
	if err := runKeyCommand(sharedDirectoryArgs, &stdout, &stderr, true, 0); err == nil || !strings.Contains(err.Error(), "directory must not be writable") {
		t.Fatalf("database in a group/world-writable directory was accepted: %v", err)
	}
}

func TestRunKeyIssueRejectsInvalidScopeAndLifetimeBeforeCreatingKey(t *testing.T) {
	database := createExistingDatabase(t)
	for _, extra := range [][]string{
		{"--expires-in", "91d"},
		{"--expires-in", "24h", "--scope", "server.inspect:*:test-server"},
		{"--expires-in", "24h", "--scope", "server.inspect:staging:test-server", "--scope", "server.inspect:staging:test-server"},
	} {
		args := []string{"issue", "--database", database, "--actor", "automation", "--audience", "controller-test", "--scope", "server.inspect:staging:test-server"}
		args = append(args, extra...)
		var stdout, stderr bytes.Buffer
		if err := runKeyCommand(args, &stdout, &stderr, true, 0); err == nil {
			t.Fatalf("invalid issuance arguments were accepted: %v", extra)
		}
		if stdout.Len() != 0 {
			t.Fatalf("invalid issuance exposed key output: %q", stdout.String())
		}
	}
}

func TestKeyCommandValidationOrder(t *testing.T) {
	const usage = "usage: controller-setup keys {issue|revoke|list} [options]\n"
	for _, tc := range []struct {
		name, args, want, stderr string
	}{
		{"no operation", "", "invalid command", usage},
		{"database before operation", "unknown", "--database must name the existing controller database", ""},
		{"unknown operation", "unknown --database missing", "invalid command", usage},
		{"arguments before operation", "issue --database missing extra", "--database must name the existing controller database", ""},
		{"mixed issue flags", "issue --database missing --key-id old", "issue does not accept revocation flags", ""},
		{"mixed revoke flags", "revoke --database missing --actor someone", "revoke does not accept issuance flags", ""},
		{"required issue flags", "issue --database missing", "issue requires --actor, --audience, --expires-in, and at least one --scope", ""},
		{"duration before scope", "issue --database missing --actor a --audience b --expires-in bad --scope bad", "--expires-in must be a Go duration between 1m and 90d", ""},
		{"scope before authorization", "issue --database missing --actor a --audience b --expires-in 1h --scope bad", "each --scope must be permission:environment:resource", ""},
		{"confirm before authorization", "revoke --database missing --key-id a --confirm-key-id b", "revoke requires --key-id and --confirm-key-id with the exact same identifier", ""},
		{"list with a key", "list --database missing --key-id a", "list accepts only --database", ""},
		{"list with a confirmation", "list --database missing --confirm-key-id a", "list accepts only --database", ""},
		{"list with issue flags", "list --database missing --actor someone", "list accepts only --database", ""},
		{"authorize before listing", "list --database missing", "key administration requires local administrator privileges", ""},
		{"authorize before opening database", "revoke --database missing --key-id a --confirm-key-id a", "key administration requires local administrator privileges", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := runKeyCommand(strings.Fields(tc.args), &stdout, &stderr, false, 1001)
			if err == nil || err.Error() != tc.want || stdout.Len() != 0 || stderr.String() != tc.stderr {
				t.Fatalf("error %v, stdout %q, stderr %q", err, stdout.String(), stderr.String())
			}
		})
	}
}

func createExistingDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "controller.db")
	db, err := store.OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}
