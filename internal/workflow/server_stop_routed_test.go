package workflow

import (
	"context"
	"encoding/json"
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
