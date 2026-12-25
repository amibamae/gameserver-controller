package controllerruntime

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

// TestReferenceControllerRecoversAnUnhealthyGame runs server.recover through a
// normally built controller, the real Velocity adapter and a loopback bridge.
// The backend is drained before the save, the unit restarts once after it, and
// players are let back in only on the new incarnation. A replay after a
// controller restart calls nothing, and the cooldown refuses a second recovery.
func TestReferenceControllerRecoversAnUnhealthyGame(t *testing.T) {
	f := newRecoverFixture(t)
	controller := f.startReady(t)
	if !controller.SupportsServerOperation("server.recover", referenceServer, referenceEnvironment) {
		t.Fatal("a server with a recover block does not offer server.recover")
	}
	f.setHealth(t, "fail")
	recovered := runKeyedReferenceOperation(t, f.ctx, controller, recoverRequest("recover-1"))

	requireReferenceServerState(t, controller, protocolstate.ServerReady)
	f.requireBridge(t, "registered", recoverBridgeChange{"drain", 0, 0}, recoverBridgeChange{"register", 1, 1})
	f.requireUnit(t, "running", 2)

	before := referenceCallCounts(t, f.f.dir)
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := f.start(t)
	replay, replayed, err := acceptKeyedReferenceOperation(t, f.ctx, restarted, recoverRequest("recover-1"))
	if err != nil || !replayed || !reflect.DeepEqual(replay.Record.Result, recovered.Result) {
		t.Fatalf("replay = replayed %v, %v, result %s; want the recorded result %s", replayed, err, replay.Record.Result, recovered.Result)
	}
	_, _, err = acceptKeyedReferenceOperation(t, f.ctx, restarted, recoverRequest("recover-2"))
	if !errors.Is(err, store.ErrRecoveryCooldown) {
		t.Fatalf("second recovery within the cooldown = %v, want ErrRecoveryCooldown", err)
	}
	if after := referenceCallCounts(t, f.f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("a replay and a refused recovery reached adapters: %v -> %v", before, after)
	}
}

// TestReferenceControllerRecoveryStopsBeforeHarm covers the refusals that must
// leave the running game and its players alone.
func TestReferenceControllerRecoveryStopsBeforeHarm(t *testing.T) {
	for _, tc := range []struct {
		name, health, backend, want string
		changes                     []recoverBridgeChange
	}{
		{"healthy game", "pass", "registered", "The game health check reported healthy, so recovery is not needed", nil},
		{"unknown health", "unknown", "registered", "The game health check could not establish the server's health", nil},
		{"backend never registered", "fail", "unregistered", "The proxy rejected the backend drain; no game save or restart was issued.",
			[]recoverBridgeChange{{"drain", 0, 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoverFixture(t)
			f.bridge.state = tc.backend
			controller := f.startReady(t)
			f.setHealth(t, tc.health)
			accepted, _, err := acceptKeyedReferenceOperation(t, f.ctx, controller, recoverRequest("recover-1"))
			if err != nil {
				t.Fatal(err)
			}
			failed := waitReferenceOperationState(t, f.ctx, controller, accepted.Record.OperationID, protocolstate.OperationFailed)
			if !strings.Contains(string(failed.Error), tc.want) {
				t.Fatalf("failure = %s, want %q", failed.Error, tc.want)
			}
			f.requireBridge(t, tc.backend, tc.changes...)
			f.requireUnit(t, "running", 1)
		})
	}
}

// TestReferenceControllerNeverRepeatsAnInterruptedRestart stops the controller
// after the unit restarted but before the reply arrived. The next controller
// cannot prove that restart, so it asks for an operator, sends no second
// restart, and keeps the backend drained.
func TestReferenceControllerNeverRepeatsAnInterruptedRestart(t *testing.T) {
	f := newRecoverFixture(t)
	controller := f.startReady(t)
	f.setHealth(t, "fail")
	interrupted := f.interrupt(t, controller, "execution.unit.restart", recoverRequest("recover-1"))

	restarted := f.start(t)
	waitRecoverNeedsOperator(t, f.ctx, restarted, interrupted.OperationID)
	if calls := referenceCallCapabilities(t, f.f.dir, "execution", "execution.unit.restart"); calls != 1 {
		t.Fatalf("restart sent %d times, want 1", calls)
	}
	f.requireBridge(t, "draining", recoverBridgeChange{"drain", 0, 0})
	f.requireUnit(t, "running", 2)
}

// TestReferenceControllerHoldsARecoveryItNoLongerTrusts removes the recover
// block while a save is unanswered. The step is not dispatched again and
// nothing restarts.
func TestReferenceControllerHoldsARecoveryItNoLongerTrusts(t *testing.T) {
	f := newRecoverFixture(t)
	controller := f.startReady(t)
	f.setHealth(t, "fail")
	interrupted := f.interrupt(t, controller, "game.save.request", recoverRequest("recover-1"))

	f.text = f.f.configText(t, false)
	restarted := f.start(t)
	waitRecoverNeedsOperator(t, f.ctx, restarted, interrupted.OperationID)
	if restarted.SupportsServerOperation("server.recover", referenceServer, referenceEnvironment) {
		t.Fatal("server.recover is still offered without its block")
	}
	f.requireUnit(t, "running", 1)
}

func waitRecoverNeedsOperator(t *testing.T, ctx context.Context, controller *Runtime, operationID string) {
	t.Helper()
	waitReferenceOperationState(t, ctx, controller, operationID, protocolstate.OperationNeedsOperator)
}

func (f recoverFixture) requireBridge(t *testing.T, state string, changes ...recoverBridgeChange) {
	t.Helper()
	gotState, address, got := f.bridge.observed()
	if gotState != state || address != recoverBackendHost || !slices.Equal(got, changes) {
		t.Fatalf("proxy backend is %s at %s after %+v; want %s at %s after %+v", gotState, address, got, state, recoverBackendHost, changes)
	}
}

func (f recoverFixture) requireUnit(t *testing.T, state string, starts int) {
	t.Helper()
	var unit referenceUnitState
	if err := referenceReadJSON((&referenceProvider{directory: f.f.dir}).unitPath(), &unit); err != nil {
		t.Fatal(err)
	}
	if want := (referenceUnitState{State: state, Starts: starts}); unit != want {
		t.Fatalf("unit = %+v, want %+v", unit, want)
	}
}

// TestReferenceRecoverRefusesAnUntrustedStep provisions a server, then checks
// a recovery step against profiles that no longer allow it. The wrapped
// workflow is nil, so reaching it would panic.
func TestReferenceRecoverRefusesAnUntrustedStep(t *testing.T) {
	f := newRecoverFixture(t)
	controller := f.startReady(t)
	profile := referenceRecoverTestProfile()
	profile.unit = referenceResource{Kind: "execution_unit", Adapter: referenceExecution, Environment: referenceEnvironment, ID: "another-unit"}
	guarded := referenceRecoverWorkflow{guard: referenceDispatchGuard{profiles: &referenceProfiles{
		store: controller.Store, servers: map[string]referenceProfile{referenceServer: profile},
	}}}
	record := store.OperationRecord{OperationType: "server.recover", Target: store.OperationTarget{ServerID: referenceServer, EnvironmentID: referenceEnvironment}}
	step := store.OperationStep{CapabilityName: "execution.unit.restart", AdapterID: referenceExecution}

	refusal := guarded.CheckPreconditions(f.ctx, record, step)
	if !errors.Is(refusal, errReferenceDispatchRefused) {
		t.Fatalf("dispatch check = %v, want a refusal", refusal)
	}
	if _, err := guarded.Reconcile(f.ctx, record, step); !errors.Is(err, errReferenceDispatchRefused) {
		t.Fatalf("reconcile = %v, want a refusal", err)
	}
	resolution, err := guarded.HandlePreconditionFailure(f.ctx, record, step, refusal)
	if err != nil || resolution.State != workflow.ResolutionNeedsOperator {
		t.Fatalf("refused dispatch resolved to %q, %v; want needs_operator", resolution.State, err)
	}
}

// TestReferenceRecoverResolvesOnlyWithItsBlock resolves the policy of a
// provisioned server with and without the recover block.
func TestReferenceRecoverResolvesOnlyWithItsBlock(t *testing.T) {
	f := newRecoverFixture(t)
	controller := f.startReady(t)
	stored, err := controller.Store.GetLogicalServer(referenceEnvironment, referenceServer)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := loadReleaseManifest(referenceManifestSettings(), f.f.configPath, referenceManifestSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{f.text, f.f.configText(t, false)} {
		value, err := config.Parse(strings.NewReader(text))
		if err != nil {
			t.Fatal(err)
		}
		profiles, err := newReferenceProfiles(controller, value, manifest)
		if err != nil {
			t.Fatal(err)
		}
		recovery, err := profiles.ResolveServerRecover(f.ctx, stored.Record)
		if strings.Contains(text, "recover:") {
			if err != nil || recovery.BackendID != recoverBackend {
				t.Fatalf("resolve with the block = %+v, %v", recovery, err)
			}
			continue
		}
		if !errors.Is(err, workflow.ErrRecoveryNotConfigured) {
			t.Fatalf("resolve without the block = %v, want ErrRecoveryNotConfigured", err)
		}
	}
}
