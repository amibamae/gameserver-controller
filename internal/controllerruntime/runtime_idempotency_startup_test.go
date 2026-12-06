package controllerruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const keyRotationDefineKey = "define-before-key-rotation"

func TestReferenceControllerRefusesInterruptedCreateWithoutRecordedKeyVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reference process adapters require Unix executable file modes")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	f, operationID, providerKey := prepareReferenceInterruptedCreate(t, ctx)

	exitLog := runtimeR6ExitLog(f.fixture)
	restartAdapter := runtimeR6Process{id: "execution.local", reports: "execution.local"}
	incomplete := f.load(t, runtimeR6ConfigText(f.fixture, exitLog, restartAdapter))
	assertMissingRecordedKeyRefusesStartup(t, f.fixture, incomplete)
	if exits := runtimeR6Exits(t, f.fixture); exits != "" {
		t.Fatalf("startup with a missing key started an adapter: %q", exits)
	}
	assertReferenceInterruptedCreate(t, f.dir, operationID, providerKey)
	assertReferenceNoRestartDispatch(t, f.dir, providerKey)

	controller := f.open(t, false)
	cleanupReferenceController(t, controller)
	assertReferenceRecoveredCreate(t, controller, operationID)
	controller.StartRunner(ctx, nil)
	completed := waitReferenceOperation(t, ctx, controller, operationID)
	assertReferenceReady(t, controller, completed)
	assertReferenceCreateReconciled(t, controller, f.dir, completed, providerKey)
}

func TestBuildRefusesRecoveryWithoutRecordedIdempotencyKeyVersion(t *testing.T) {
	f := newFixture(t)
	value := f.load(t, runtimeR6ConfigText(f, runtimeR6ExitLog(f)))
	runtimeR6IdempotencyKeys(&value)
	writeStartupKey(t, f, "v1")
	writeStartupKey(t, f, "v2")
	principal := authkey.Principal{KeyID: "key-1", ActorID: "operator", Scopes: []authkey.Scope{
		{Permission: "server.define", Environment: "staging", Resource: "paper-new"},
	}}
	accepted := acceptDefineBeforeKeyRotation(t, f, value, principal)

	for _, tc := range []struct {
		name string
		keys config.IdempotencyKeys
	}{
		{"no configured keyring", config.IdempotencyKeys{}},
		{"configured replacement without the recorded version", config.IdempotencyKeys{
			Active: "v2", Versions: map[string]string{"v2": "systemd-credential://idempotency-v2"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			incomplete := value
			incomplete.Controller.IdempotencyKeys = tc.keys
			assertMissingRecordedKeyRefusesStartup(t, f, incomplete)
		})
	}

	value.Controller.IdempotencyKeys.Active = "v2"
	value.Controller.IdempotencyKeys.Versions["v2"] = "systemd-credential://idempotency-v2"
	assertRecoveredDefineUsesOriginalOperation(t, f, value, principal, accepted)
}

func writeStartupKey(t *testing.T, f fixture, version string) {
	t.Helper()
	path := filepath.Join(f.credentials, "idempotency-"+version)
	if err := os.WriteFile(path, []byte(strings.Repeat(version, 16)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func acceptDefineBeforeKeyRotation(t *testing.T, f fixture, value config.Config, principal authkey.Principal) store.StoredOperation {
	t.Helper()
	controller, err := f.build(t, value, f.credentials)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := controller.Close(); err != nil {
			t.Error(err)
		}
	}()
	accepted, replayed, err := controller.Accept(context.Background(), principal, keyRotationDefineKey, defineRecord(testDefinition))
	if err != nil || replayed || accepted.Record.Status != protocolstate.OperationPending {
		t.Fatalf("define before rotation = %q, replayed %v, %v, want a newly accepted pending operation", accepted.Record.Status, replayed, err)
	}
	return accepted
}

func assertMissingRecordedKeyRefusesStartup(t *testing.T, f fixture, value config.Config) {
	t.Helper()
	controller, err := f.build(t, value, f.credentials)
	if controller != nil {
		if closeErr := controller.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		t.Fatal("controller started without the recorded verifier version")
	}
	const message = "check retained idempotency key versions: an idempotency verifier key version is unavailable: v1"
	if !errors.Is(err, store.ErrKeyVersionMissing) || err.Error() != message {
		t.Fatalf("startup error = %v, want %q", err, message)
	}
}

func assertRecoveredDefineUsesOriginalOperation(t *testing.T, f fixture, value config.Config, principal authkey.Principal, accepted store.StoredOperation) {
	t.Helper()
	controller, err := f.build(t, value, f.credentials)
	if err != nil {
		t.Fatalf("startup with restored key version: %v", err)
	}
	cleanupReferenceController(t, controller)
	id := accepted.Record.OperationID
	pending, err := controller.Store.GetOperation(id)
	if err != nil || pending.Record.Status != protocolstate.OperationPending || pending.Revision != accepted.Revision {
		t.Fatalf("operation after refused startups = %q, revision %d, %v", pending.Record.Status, pending.Revision, err)
	}
	scope := store.LogicalServerLockScope("staging", "paper-new")
	if lock, err := controller.Store.GetResourceLock(scope); err != nil || lock.OperationID != id {
		t.Fatalf("lock after refused startups = %q, %v, want %q", lock.OperationID, err, id)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	controller.StartRunner(ctx, nil)
	finished := waitReferenceOperationState(t, ctx, controller, id, protocolstate.OperationSucceeded)
	replay, replayed, err := controller.Accept(ctx, principal, keyRotationDefineKey, defineRecord(testDefinition))
	if err != nil || !replayed || replay.Record.OperationID != finished.OperationID {
		t.Fatalf("retry with a restored keyring = %q, replayed %v, %v, want %q", replay.Record.OperationID, replayed, err, id)
	}
}
