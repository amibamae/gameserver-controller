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
		state                       protocolstate.ServerState
		changes                     []recoverBridgeChange
	}{
		{"healthy game", "pass", "registered", "The game health check reported healthy, so recovery is not needed", protocolstate.ServerReady, nil},
		{"unknown health", "unknown", "registered", "The game health check could not establish the server's health", protocolstate.ServerReady, nil},
		{"backend never registered", "fail", "unregistered", "The proxy rejected the backend drain; no game save or restart was issued.", protocolstate.ServerDegraded,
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
			requireReferenceServerState(t, controller, tc.state)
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

// TestReferenceControllerHoldsARecoveryItNoLongerTrusts changes the
// configuration while a readiness check, which could safely be repeated, is
// unanswered. The new controller neither repeats it nor registers the backend.
func TestReferenceControllerHoldsARecoveryItNoLongerTrusts(t *testing.T) {
	for name, change := range map[string]func(recoverFixture) string{
		"recover block removed": func(f recoverFixture) string { return f.f.configText(t, false) },
		"another backend": func(f recoverFixture) string {
			return replaceReferenceConfig(t, f.text, "backends: [{id: "+recoverBackend, "backends: [{id: paper-other")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRecoverFixture(t)
			controller := f.startReady(t)
			f.setHealth(t, "fail")
			interrupted := f.interrupt(t, controller, "game.readiness.check", recoverRequest("recover-1"))
			checks := referenceCallCapabilities(t, f.f.dir, "game", "game.readiness.check")

			f.text = change(f)
			restarted := f.start(t)
			waitRecoverNeedsOperator(t, f.ctx, restarted, interrupted.OperationID)
			if again := referenceCallCapabilities(t, f.f.dir, "game", "game.readiness.check"); again != checks {
				t.Fatalf("readiness checked %d times, want %d", again, checks)
			}
			f.requireBridge(t, "draining", recoverBridgeChange{"drain", 0, 0})
			f.requireUnit(t, "running", 2)
		})
	}
}

// TestReferenceControllerFinishesARecoveryStoppedDuringReadiness stops the
// controller during the readiness check after the restart. The next controller
// repeats only that check and lets players back in.
func TestReferenceControllerFinishesARecoveryStoppedDuringReadiness(t *testing.T) {
	f := newRecoverFixture(t)
	controller := f.startReady(t)
	f.setHealth(t, "fail")
	interrupted := f.interrupt(t, controller, "game.readiness.check", recoverRequest("recover-1"))
	requireInterruptedRead(t, f.f.dir, interrupted.OperationID, "check-readiness")

	restarted := f.start(t)
	requireOnlyRepeat(t, waitReferenceOperation(t, f.ctx, restarted, interrupted.OperationID), "check-readiness")
	requireReferenceServerState(t, restarted, protocolstate.ServerReady)
	f.requireBridge(t, "registered", recoverBridgeChange{"drain", 0, 0}, recoverBridgeChange{"register", 1, 1})
	f.requireUnit(t, "running", 2)
}

// TestReferenceControllerWaitsForARegisteredBackend registers a backend that
// misses the proxy's health probe at first. The recovery waits, and finishes by
// inspection once players can be routed, without registering again.
func TestReferenceControllerWaitsForARegisteredBackend(t *testing.T) {
	f := newRecoverFixture(t)
	controller := f.startReady(t)
	f.setHealth(t, "fail")
	f.bridge.setUnhealthy(true)
	accepted, _, err := acceptKeyedReferenceOperation(t, f.ctx, controller, recoverRequest("recover-1"))
	if err != nil {
		t.Fatal(err)
	}
	waitReferenceOperationState(t, f.ctx, controller, accepted.Record.OperationID, protocolstate.OperationWaiting)

	f.bridge.setUnhealthy(false)
	waitReferenceOperation(t, f.ctx, controller, accepted.Record.OperationID)
	requireReferenceServerState(t, controller, protocolstate.ServerReady)
	f.requireBridge(t, "registered", recoverBridgeChange{"drain", 0, 0}, recoverBridgeChange{"register", 1, 1})
	f.requireUnit(t, "running", 2)
}

// TestReferenceControllerRecoversADegradedGame restarts a game whose health
// check only warns.
func TestReferenceControllerRecoversADegradedGame(t *testing.T) {
	f := newRecoverFixture(t)
	controller := f.startReady(t)
	f.setHealth(t, "warn")
	runKeyedReferenceOperation(t, f.ctx, controller, recoverRequest("recover-1"))
	f.requireUnit(t, "running", 2)
}

// TestReferenceControllerNeverStopsARoutedServerAsUndrained stops a server
// that has players routed to it. The default stop asks for a drain, which is
// not integrated, so it is refused before any call. A stop without one runs
// and leaves the backend alone.
func TestReferenceControllerNeverStopsARoutedServerAsUndrained(t *testing.T) {
	f := newRecoverFixture(t)
	controller := f.startReady(t)
	before := referenceCallCounts(t, f.f.dir)
	_, _, err := acceptKeyedReferenceOperation(t, f.ctx, controller, referenceRequest{"server.stop", "stop-1", referenceDocument{}})
	const want = "configured proxy drain requires a trusted proxy profile and adapter integration"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("stop with the default drain = %v, want %q", err, want)
	}
	if after := referenceCallCounts(t, f.f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("a refused stop reached adapters: %v -> %v", before, after)
	}
	f.requireUnit(t, "running", 1)

	stopped := runKeyedReferenceOperation(t, f.ctx, controller, referenceRequest{"server.stop", "stop-2", referenceDocument{"drain": false}})
	if !strings.Contains(string(stopped.Result), `"proxy_drain":{"outcome":"not_requested"}`) {
		t.Fatalf("stop result = %s, want the drain reported as not requested", stopped.Result)
	}
	f.requireUnit(t, "stopped", 1)
	f.requireBridge(t, "registered")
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
// a recorded drain against its own profile and against one that names another
// backend. The wrapped workflow is nil, so reaching it would panic.
func TestReferenceRecoverRefusesAnUntrustedStep(t *testing.T) {
	f := newRecoverFixture(t)
	controller := f.startReady(t)
	profiles := f.referenceProfiles(t, controller, f.text)
	guarded := referenceRecoverWorkflow{guard: referenceDispatchGuard{profiles: profiles}}
	target := (&referenceProvider{}).gameTarget()
	target["backend_id"] = recoverBackend
	step := store.OperationStep{CapabilityName: "integration.proxy.backend.drain", AdapterID: recoverTestProxy, Input: referenceJSON(t, referenceDocument{"target": target})}
	record := store.OperationRecord{OperationType: "server.recover", Steps: []store.OperationStep{step},
		Target: store.OperationTarget{ServerID: referenceServer, EnvironmentID: referenceEnvironment}}
	if err := profiles.checkRecordedStep(f.ctx, record, step); err != nil {
		t.Fatalf("the exact recorded drain was refused: %v", err)
	}

	profiles.servers[referenceServer].recover.BackendID = "another-backend"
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

// referenceProfiles builds the profiles a controller with text would use.
func (f recoverFixture) referenceProfiles(t *testing.T, controller *Runtime, text string) *referenceProfiles {
	t.Helper()
	manifest, err := loadReleaseManifest(referenceManifestSettings(), f.f.configPath, referenceManifestSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	value, err := config.Parse(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := newReferenceProfiles(controller, value, manifest)
	if err != nil {
		t.Fatal(err)
	}
	return profiles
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
	for _, text := range []string{f.text, f.f.configText(t, false)} {
		profiles := f.referenceProfiles(t, controller, text)
		recovery, err := profiles.ResolveServerRecover(f.ctx, stored.Record)
		if strings.Contains(text, "recover:") {
			if err != nil || recovery.BackendID != recoverBackend {
				t.Fatalf("resolve with the block = %+v, %v", recovery, err)
			}
			undeployed := stored.Record
			undeployed.LifecycleEvents = nil
			if _, err := profiles.ResolveServerRecover(f.ctx, undeployed); err == nil || err.Error() != "reference runtime requires recorded successful provisioning for this server" {
				t.Fatalf("resolve without provisioning evidence = %v", err)
			}
			continue
		}
		if !errors.Is(err, workflow.ErrRecoveryNotConfigured) {
			t.Fatalf("resolve without the block = %v, want ErrRecoveryNotConfigured", err)
		}
	}
}

// TestReferenceControllerNeverStopsAServerThatMovedBehindAProxy accepts a
// default stop while the server has no proxy, then restarts the controller with
// one before the stop runs. The stop ends without a save or a stop, and the
// operator can then stop the still ready server without a drain.
func TestReferenceControllerNeverStopsAServerThatMovedBehindAProxy(t *testing.T) {
	f := newRecoverFixture(t)
	routed := f.text
	f.text = f.f.configText(t, false)
	if err := f.startReady(t).Close(); err != nil {
		t.Fatal(err)
	}
	idle := f.f.openConfig(t, f.text)
	accepted, _, err := acceptKeyedReferenceOperation(t, f.ctx, idle, referenceRequest{"server.stop", "stop-1", referenceDocument{}})
	if closeErr := idle.Close(); err != nil || closeErr != nil {
		t.Fatalf("accept the stop = %v, close = %v", err, closeErr)
	}

	f.text = routed
	controller := f.start(t)
	failed := waitReferenceOperationState(t, f.ctx, controller, accepted.Record.OperationID, protocolstate.OperationFailed)
	const want = "The server is now behind a proxy whose drain is not integrated; no game save or stop call was issued."
	if !strings.Contains(string(failed.Error), want) {
		t.Fatalf("failure = %s, want %q", failed.Error, want)
	}
	if saves := referenceCallCapabilities(t, f.f.dir, "game", "game.save.request"); saves != 0 {
		t.Fatalf("save requests = %d, want none", saves)
	}
	f.requireUnit(t, "running", 1)
	f.requireBridge(t, "registered")
	requireReferenceServerState(t, controller, protocolstate.ServerReady)
	runKeyedReferenceOperation(t, f.ctx, controller, referenceRequest{"server.stop", "stop-2", referenceDocument{"drain": false}})
	requireReferenceServerState(t, controller, protocolstate.ServerStopped)
}
