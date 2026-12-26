package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// TestServerStopOfARoutedServer plans a stop for a server that only the
// controller configuration routes through a proxy. Its stored definition names
// no network profile. A stop that wants a drain is refused, as is the default.
func TestServerStopOfARoutedServer(t *testing.T) {
	const refusal = "configured proxy drain requires a trusted proxy profile and adapter integration"
	fixture := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
	profile := ServerStopProfile{GameReleaseID: startTestRelease, UnitRef: json.RawMessage(startTestUnit), ProxyRouted: true}
	workflow, err := NewServerStopWorkflow(fixture.base.store, fixture.base.registry, fixture.base.schemas,
		stopProfileFunc(func(context.Context, store.LogicalServer) (ServerStopProfile, error) { return profile, nil }))
	if err != nil {
		t.Fatal(err)
	}
	for parameters, want := range map[string]string{`{}`: refusal, `{"drain":true}`: refusal, `{"drain":false}`: ""} {
		got := ""
		steps, err := workflow.BuildPlan(context.Background(), stopOperationRecord(fixture.base.schemas.ProtocolVersion(), json.RawMessage(parameters)))
		if err != nil {
			got = err.Error()
		}
		if got != want || (len(steps) > 0) != (want == "") {
			t.Fatalf("stop with %s = %d steps, %q; want %q", parameters, len(steps), got, want)
		}
	}
}

// newRoutedStop returns a stop workflow whose server is behind a proxy, and the
// profile it resolves, which a test may change.
func newRoutedStop(t *testing.T) (*ServerStopWorkflow, *ServerStopProfile, store.OperationRecord) {
	t.Helper()
	fixture := newServerStopFixture(t, adapter.OutcomeCompleted, adapter.OutcomeCompleted)
	profile := &ServerStopProfile{GameReleaseID: startTestRelease, UnitRef: json.RawMessage(startTestUnit), ProxyRouted: true}
	workflow, err := NewServerStopWorkflow(fixture.base.store, fixture.base.registry, fixture.base.schemas,
		stopProfileFunc(func(context.Context, store.LogicalServer) (ServerStopProfile, error) { return *profile, nil }))
	if err != nil {
		t.Fatal(err)
	}
	return workflow, profile, fixture.operation.Record
}

var routedStopServer = store.LogicalServer{EnvironmentID: startTestEnvID, ExecutionAdapterID: "execution.fake"}

// TestServerStopRechecksTheProxyBeforeEveryStep puts the server behind a proxy
// after a stop was accepted. Until the game save the stop fails cleanly. After
// the save it needs an operator.
func TestServerStopRechecksTheProxyBeforeEveryStep(t *testing.T) {
	workflow, _, operation := newRoutedStop(t)
	for step, want := range map[string]ResolutionState{
		stopInspectInstanceStep: ResolutionDefinitiveError, stopInspectUnitStep: ResolutionDefinitiveError,
		stopSaveGameStep: ResolutionDefinitiveError, stopRuntimeStep: ResolutionNeedsOperator,
	} {
		cause := workflow.CheckPreconditions(context.Background(), operation, store.OperationStep{StepID: step})
		if !errors.Is(cause, errStopDrainUnsupported) {
			t.Errorf("%s behind a proxy = %v, want %v", step, cause, errStopDrainUnsupported)
		}
		resolution, err := workflow.HandlePreconditionFailure(context.Background(), operation, store.OperationStep{StepID: step}, cause)
		if err != nil || resolution.State != want {
			t.Errorf("%s refusal = %s, %v; want %s", step, resolution.State, err, want)
		}
	}
}

func TestServerStopRecheckResults(t *testing.T) {
	workflow, profile, operation := newRoutedStop(t)
	for _, test := range []struct{ name, parameters, release, want string }{
		{"no drain asked for", `{"drain":false}`, startTestRelease, ""},
		{"unreadable parameters", `{"drain":"no"}`, startTestRelease, "decode accepted server.stop parameters"},
		{"unusable profile", `{}`, "", "trusted stop profile must resolve a bounded game release"},
	} {
		operation.RequestSnapshot.Parameters, profile.GameReleaseID = json.RawMessage(test.parameters), test.release
		got := ""
		if err := workflow.checkStopNeedsNoDrain(context.Background(), operation, routedStopServer); err != nil {
			got = err.Error()
		}
		if got != test.want {
			t.Errorf("%s: %q, want %q", test.name, got, test.want)
		}
	}
}

// TestServerStopFailureKeepsAHealthyServerReady projects a stop that failed
// before the save. Only a stop that found no fault leaves the server ready.
func TestServerStopFailureKeepsAHealthyServerReady(t *testing.T) {
	f := newStartStopR3Fixture(t)
	stopped := startStopR3Stopped(t, f, `{}`)
	unsent := func(step *store.OperationStep) {
		step.Attempt, step.Output, step.Status = 0, nil, protocolstate.StepPending
	}
	sent := func(status protocolstate.StepStatus) func(*store.OperationStep) {
		return func(step *store.OperationStep) { step.Attempt, step.Status = 1, status }
	}
	seen, broken := sent(protocolstate.StepSucceeded), sent(protocolstate.StepFailed)
	inactive := func(step *store.OperationStep) {
		seen(step)
		step.Output = json.RawMessage(strings.Replace(string(step.Output), `"active"`, `"stopped"`, 1))
	}
	idle := func(step *store.OperationStep) {
		seen(step)
		step.Output = json.RawMessage(strings.Replace(string(step.Output), `"running"`, `"stopped"`, 1))
	}
	for _, test := range []struct {
		name                 string
		instance, unit, save func(*store.OperationStep)
		want                 protocolstate.ServerState
	}{
		{"nothing sent", unsent, unsent, unsent, protocolstate.ServerReady},
		{"instance active", seen, unsent, unsent, protocolstate.ServerReady},
		{"unit running", seen, seen, unsent, protocolstate.ServerReady},
		{"instance inspection failed", broken, unsent, unsent, protocolstate.ServerDegraded},
		{"instance inactive", inactive, unsent, unsent, protocolstate.ServerDegraded},
		{"unit inspection failed", seen, broken, unsent, protocolstate.ServerDegraded},
		{"unit not running", seen, idle, unsent, protocolstate.ServerDegraded},
		{"save sent", seen, seen, broken, protocolstate.ServerDegraded},
	} {
		t.Run(test.name, func(t *testing.T) {
			operation := stopped
			operation.Steps = slices.Clone(stopped.Steps)
			operation.Status = protocolstate.OperationFailed
			startStopR3SetStep(&operation, stopInspectInstanceStep, test.instance)
			startStopR3SetStep(&operation, stopInspectUnitStep, test.unit)
			startStopR3SetStep(&operation, stopSaveGameStep, test.save)
			f.server().LifecycleState = protocolstate.ServerReady
			next, changed, err := f.stop.ProjectLifecycle(operation, f.servers.record)
			startStopR3CheckProjection(t, next, changed, err,
				startStopR3Projection{state: test.want, desired: "stopped", changed: test.want != protocolstate.ServerReady})
		})
	}
}
