package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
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
	return workflow, profile, stopOperationRecord(fixture.base.schemas.ProtocolVersion(), json.RawMessage(`{}`))
}

var routedStopServer = store.LogicalServer{EnvironmentID: startTestEnvID, ExecutionAdapterID: "execution.fake"}

// TestServerStopRechecksTheProxyBeforeEveryStep puts the server behind a proxy
// after a stop was accepted. Until the game save the stop fails cleanly. After
// the save it needs an operator.
func TestServerStopRechecksTheProxyBeforeEveryStep(t *testing.T) {
	workflow, _, operation := newRoutedStop(t)
	server := routedStopServer
	cause := workflow.checkStopNeedsNoDrain(context.Background(), operation, server)
	if !errors.Is(cause, errStopDrainUnsupported) {
		t.Fatalf("recheck behind a proxy = %v, want %v", cause, errStopDrainUnsupported)
	}
	for step, want := range map[string]ResolutionState{
		stopInspectInstanceStep: ResolutionDefinitiveError, stopInspectUnitStep: ResolutionDefinitiveError,
		stopSaveGameStep: ResolutionDefinitiveError, stopRuntimeStep: ResolutionNeedsOperator,
	} {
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
