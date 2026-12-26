package main

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// This test follows the restore steps in docs/ALWAYS_ON_HOST_RECOVERY.md with
// the real commands and a real state database: snapshot, verify the copy,
// restore it, revoke again what was revoked later, and only then serve.
//
// Revocation uses authkey.Manager, as `controller-setup keys revoke` does.
// That command itself needs Linux and root. server.define has no adapter
// steps, so nothing here shows how a provider side effect is reconciled.

func TestRestoredSnapshotServesWithLaterRevocationReapplied(t *testing.T) {
	value, _ := servingConfig(t)
	statePath := value.Controller.StateStore.Path
	configPath := writeSnapshotConfig(t, statePath)
	submitter := issueTestKey(t, statePath)
	location := acceptWithoutRunning(t, value, configPath, submitter.Secret)
	operationURL := "https://" + value.Controller.ManagementAPI.ListenAddress + location

	copied := snapshotAndCopy(t, configPath)

	// The original host goes on after the snapshot: the key is revoked,
	// another one is issued, and the operation finishes.
	late := revokeAndIssueReader(t, statePath, submitter.ID)
	t.Run("original host", func(t *testing.T) {
		client := startTestHTTPS(t, value, configPath)
		pollUntilSucceeded(t, client, operationURL, late.Secret)
		requireKeyRefused(t, client, operationURL, submitter.Secret)
	})

	restoreSnapshot(t, copied, statePath)
	requireSnapshotSecurityState(t, statePath, submitter, late)
	reader := reapplyRevocations(t, statePath, submitter.ID, late.ID)

	t.Run("restored host", func(t *testing.T) {
		client := startTestHTTPS(t, value, configPath)
		operation := pollUntilSucceeded(t, client, operationURL, reader.Secret)
		if operation.ActorID != submitter.ActorID {
			t.Fatalf("operation actor = %q, want %q", operation.ActorID, submitter.ActorID)
		}
		requireKeyRefused(t, client, operationURL, submitter.Secret)
		requireKeyRefused(t, client, operationURL, late.Secret)
	})
	requireOneFinishedOperation(t, statePath, location)
}

// snapshotAndCopy takes a snapshot, copies both files as if off the host, and
// verifies the copy. It returns the path of the copied snapshot.
func snapshotAndCopy(t *testing.T, configPath string) string {
	t.Helper()
	taken := filepath.Join(t.TempDir(), "state.snapshot")
	manifest, err := runSnapshotCommand("state-snapshot", "--config", configPath, "--output", taken)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Operations != 1 || manifest.UnfinishedOperations != 1 {
		t.Fatalf("snapshot contents = %+v, want one unfinished operation", manifest.SnapshotContents)
	}
	copied := filepath.Join(t.TempDir(), "state.snapshot")
	copyStateFile(t, taken, copied)
	copyStateFile(t, taken+".json", copied+".json")
	if verified, err := runSnapshotCommand("state-verify", "--snapshot", copied); err != nil || verified != manifest {
		t.Fatalf("copied snapshot = %+v, %v, want %+v", verified, err, manifest)
	}
	return copied
}

func copyStateFile(t *testing.T, from, to string) {
	t.Helper()
	content, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

// restoreSnapshot loses the database, verifies the snapshot again and puts it
// in place without its manifest.
func restoreSnapshot(t *testing.T, snapshot, statePath string) {
	t.Helper()
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if _, err := runSnapshotCommand("state-verify", "--snapshot", snapshot); err != nil {
		t.Fatal(err)
	}
	copyStateFile(t, snapshot, statePath)
}

// requireSnapshotSecurityState shows why the revocation must be repeated: the
// restored database accepts the revoked key again, and does not know the key
// issued after the snapshot.
func requireSnapshotSecurityState(t *testing.T, statePath string, revoked, late authkey.IssuedKey) {
	t.Helper()
	withRestartKeyManager(t, statePath, func(manager *authkey.Manager) {
		now := time.Now().UTC()
		if principal, err := manager.Authenticate(revoked.Secret, "controller-test", now); err != nil || principal.KeyID != revoked.ID {
			t.Fatalf("key revoked after the snapshot = %q, %v, want it active again", principal.KeyID, err)
		}
		if _, err := manager.Authenticate(late.Secret, "controller-test", now); !errors.Is(err, authkey.ErrUnauthenticated) {
			t.Fatalf("key issued after the snapshot = %v, want %v", err, authkey.ErrUnauthenticated)
		}
	})
}

// reapplyRevocations repeats the off-host list of revoked keys, which here
// also names a key the snapshot never held, and issues a new reader.
func reapplyRevocations(t *testing.T, statePath, revokedID, unknownID string) authkey.IssuedKey {
	t.Helper()
	withRestartKeyManager(t, statePath, func(manager *authkey.Manager) {
		if err := manager.Revoke(unknownID, "operator-security", time.Now().UTC()); !errors.Is(err, store.ErrAPIKeyNotFound) {
			t.Fatalf("revoke a key the snapshot never held = %v, want %v", err, store.ErrAPIKeyNotFound)
		}
	})
	return revokeAndIssueReader(t, statePath, revokedID)
}

func requireKeyRefused(t *testing.T, client *http.Client, url, secret string) {
	t.Helper()
	if status, body := get(t, client, url, secret); status != http.StatusUnauthorized || strings.TrimSpace(body) != unauthorizedProblem {
		t.Fatalf("refused key = %d %s, want the generic 401 problem", status, body)
	}
}

// requireOneFinishedOperation requires that the restored controller finished
// the recorded operation and did not start another.
func requireOneFinishedOperation(t *testing.T, statePath, location string) {
	t.Helper()
	contents, err := store.InspectSnapshot(statePath)
	if err != nil || contents.Operations != 1 || contents.UnfinishedOperations != 0 {
		t.Fatalf("restored store = %+v, %v, want one finished operation", contents, err)
	}
	database, err := store.OpenBolt(statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	servers, err := database.ListLogicalServers()
	if err != nil || len(servers) != 1 || "/v1/operations/"+servers[0].Record.LastOperationID != location {
		t.Fatalf("restored servers = %+v, %v, want one defined by %s", servers, err, location)
	}
}
