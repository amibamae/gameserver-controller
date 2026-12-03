package workflow

import (
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// preflightProtocolAdapters reports a descriptor whose supported protocol
// versions are replaced, while the registry's own version stays unchanged.
type preflightProtocolAdapters struct {
	adapterRuntime
	protocolVersions []string
}

func (a preflightProtocolAdapters) Descriptor(adapterID string) (adapter.Descriptor, error) {
	descriptor, err := a.adapterRuntime.Descriptor(adapterID)
	descriptor.ProtocolVersions = a.protocolVersions
	return descriptor, err
}

// TestPreflightDispatchTimeVersionChecks pins the dispatch-time refusals that
// stop a step from reaching an adapter that no longer offers the recorded
// capability version or operation protocol version.
func TestPreflightDispatchTimeVersionChecks(t *testing.T) {
	tests := []struct {
		name    string
		version string
		prepare func(*Engine)
		mutate  func(*store.OperationStep)
		want    string
	}{
		{name: "matching versions pass", version: "1"},
		{name: "recorded capability version is unavailable", version: "2", want: "recorded capability version is unavailable"},
		{
			name: "adapter does not support the operation protocol version", version: "1",
			prepare: func(e *Engine) {
				e.adapters = preflightProtocolAdapters{adapterRuntime: e.adapters, protocolVersions: []string{"0.0.0-other"}}
			},
			want: "recorded adapter does not support operation protocol version",
		},
		{
			name: "recorded adapter is unavailable", version: "1",
			mutate: func(s *store.OperationStep) { s.AdapterID = "hosting.missing" },
			want:   "recorded adapter is unavailable",
		},
		{
			name: "recorded capability is unavailable", version: "1",
			mutate: func(s *store.OperationStep) { s.CapabilityName = "hosting.fake.other" },
			want:   "recorded capability is unavailable",
		},
		{
			name: "incomplete invocation plan", version: "1",
			mutate: func(s *store.OperationStep) { s.CapabilityVersion = "" },
			want:   "step does not contain a complete adapter invocation plan",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newEngineFixture(t, "preflight-versions", test.version, nil)
			if test.prepare != nil {
				test.prepare(fixture.engine)
			}
			step := fixture.operation.Record.Steps[0]
			if test.mutate != nil {
				test.mutate(&step)
			}
			capability, err := fixture.engine.preflight(fixture.operation.Record, step)
			if test.want == "" {
				if err != nil {
					t.Fatalf("preflight error = %v, want nil", err)
				}
				if capability.Name != testCapability || capability.Version != "1" {
					t.Fatalf("capability = %s@%s, want %s@1", capability.Name, capability.Version, testCapability)
				}
				return
			}
			if err == nil || err.Error() != test.want {
				t.Fatalf("preflight error = %v, want %q", err, test.want)
			}
		})
	}
}
