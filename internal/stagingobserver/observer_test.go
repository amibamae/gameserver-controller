package stagingobserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/capturestream"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/stagingattach"
)

const (
	testDigest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	unitAction = "execution.unit.inspect"
	gameAction = "game.validate_installation"
)

func testPins() Pins {
	return Pins{
		ServerID: "paper-stage", EnvironmentID: "staging", HostingAdapterID: "hosting.proxmox",
		InstanceID: "pve-stage/410", UnitID: "staging-paper.service", ReleaseID: "paper-1.21.1",
		ExecutionAdapterID: "execution.staging", GameAdapterID: "game.staging",
	}
}

func testUnitInput() json.RawMessage {
	return json.RawMessage(`{"unit_ref":{"adapter_id":"execution.staging","environment_id":"staging","resource_kind":"systemd-unit","external_id":"staging-paper.service"}}`)
}

func testGameInput() json.RawMessage {
	return json.RawMessage(`{"target":{"server_id":"paper-stage","environment_id":"staging","instance_ref":{"external_id":"pve-stage/410","environment_id":"staging","resource_kind":"instance","adapter_id":"hosting.proxmox"}},"release_id":"paper-1.21.1"}`)
}

func requestFor(action string, raw json.RawMessage) adapter.InvokeRequest {
	return adapter.InvokeRequest{JSONRPC: "2.0", ID: "observation", Method: "adapter.invoke", Params: adapter.InvokeParams{
		ProtocolVersion: supportedProtocol, Capability: action, Input: raw,
		RequestContext: adapter.RequestContext{
			RequestID: "observation", CorrelationID: "correlation", EnvironmentID: "staging", ServerID: "paper-stage",
			Deadline: time.Now().Add(time.Minute),
		},
	}}
}

func TestObserversSatisfyStagingGuestVerification(t *testing.T) {
	registry := loadObserverRegistry(t)
	pins := testPins()
	digests := map[string]string{"paper": testDigest}
	unitCalls, gameCalls := 0, 0
	unit := requireObserver(t, func() (adapter.Implementation, error) {
		return NewSystemd(registry.ProtocolVersion(), pins, func(context.Context) error {
			unitCalls++
			return nil
		})
	})
	game := requireObserver(t, func() (adapter.Implementation, error) {
		return NewPaper(registry.ProtocolVersion(), pins, digests, func(context.Context) (map[string]string, error) {
			gameCalls++
			return digests, nil
		})
	})
	registerObserver(t, registry, unit, unitAction, "2")
	registerObserver(t, registry, game, gameAction, "1")

	err := stagingattach.VerifyGuest(t.Context(), registry, stagingattach.GuestPins{
		ServerID: pins.ServerID, EnvironmentID: pins.EnvironmentID, HostingAdapterID: pins.HostingAdapterID,
		InstanceID: pins.InstanceID, UnitID: pins.UnitID, ReleaseID: pins.ReleaseID, Artifacts: digests,
		ExecutionAdapterID: pins.ExecutionAdapterID, GameAdapterID: pins.GameAdapterID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if unitCalls != 1 || gameCalls != 1 {
		t.Fatalf("observation counts = %d systemd, %d Paper, want one each", unitCalls, gameCalls)
	}
}

func loadObserverRegistry(t *testing.T) *adapter.Registry {
	t.Helper()
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := adapter.NewRegistry(schemas)
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func requireObserver(t *testing.T, create func() (adapter.Implementation, error)) adapter.Implementation {
	t.Helper()
	implementation, err := create()
	if err != nil {
		t.Fatal(err)
	}
	return implementation
}

func registerObserver(t *testing.T, registry *adapter.Registry, implementation adapter.Implementation, capability, version string) {
	t.Helper()
	published := implementation.Descriptor().Capabilities
	if len(published) != 1 {
		t.Fatalf("advertised %d capabilities, want one", len(published))
	}
	if published[0].Name != capability || published[0].Version != version || published[0].Mutating {
		t.Fatalf("unexpected descriptor: %+v", published[0])
	}
	if err := registry.Register(implementation); err != nil {
		t.Fatal(err)
	}
}

func TestUnitObserverRejectsUnboundRequestsBeforeInspection(t *testing.T) {
	const (
		inputError    = "staging observer input does not match the configured target"
		envelopeError = "invalid staging observer request envelope"
		contextError  = "staging observer request context does not match the configured scope"
	)
	tests := []struct {
		name   string
		change func(*adapter.InvokeRequest)
		want   string
	}{
		{"capability", func(r *adapter.InvokeRequest) { r.Params.Capability = "execution.unit.start" }, "adapter does not advertise capability"},
		{"version", func(r *adapter.InvokeRequest) { r.Params.ProtocolVersion = "0.9.0" }, "unsupported staging observer protocol version"},
		{"rpc", func(r *adapter.InvokeRequest) { r.JSONRPC = "1.0" }, envelopeError},
		{"method", func(r *adapter.InvokeRequest) { r.Method = "adapter.describe" }, envelopeError},
		{"id", func(r *adapter.InvokeRequest) { r.ID = "different" }, envelopeError},
		{"server", func(r *adapter.InvokeRequest) { r.Params.RequestContext.ServerID = "production" }, contextError},
		{"environment", func(r *adapter.InvokeRequest) { r.Params.RequestContext.EnvironmentID = "production" }, contextError},
		{"correlation", func(r *adapter.InvokeRequest) { r.Params.RequestContext.CorrelationID = "" }, contextError},
		{"operation", func(r *adapter.InvokeRequest) { r.Params.RequestContext.OperationID = "operation" }, contextError},
		{"step", func(r *adapter.InvokeRequest) { r.Params.RequestContext.StepID = "step" }, contextError},
		{"idempotency", func(r *adapter.InvokeRequest) { r.Params.RequestContext.IdempotencyKey = "claim" }, contextError},
		{"secrets", func(r *adapter.InvokeRequest) { r.Params.RequestContext.SecretRefs = []adapter.SecretReference{{}} }, contextError},
		{"streams", func(r *adapter.InvokeRequest) {
			r.Params.RequestContext.StreamTransfers = []capturestream.Reference{{}}
		}, contextError},
		{"unnamed deadline", func(r *adapter.InvokeRequest) { r.Params.RequestContext.Deadline = time.Time{} }, errObservationExpired.Error()},
		{"expired deadline", func(r *adapter.InvokeRequest) { r.Params.RequestContext.Deadline = time.Now().Add(-time.Second) }, errObservationExpired.Error()},
		{"unit", changeInput("staging-paper.service", "other-paper.service"), inputError},
		{"adapter", changeInput("execution.staging", "execution.other"), inputError},
		{"kind", changeInput("systemd-unit", "systemd-socket"), inputError},
		{"case insensitive keys", changeInput("unit_ref", "UNIT_REF"), inputError},
		{"duplicated resource fields", changeInput(`"adapter_id":"execution.staging"`, `"adapter_id":"execution.staging","adapter_id":"execution.staging"`), inputError},
		{"extra resource fields", changeInput(`"adapter_id":"execution.staging"`, `"adapter_id":"execution.staging","extra":"value"`), inputError},
		{"oversized input", changeInput("{", "{"+strings.Repeat(" ", maxInputBytes)), inputError},
		{"malformed JSON", changeInput("{", "["), inputError},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			unit := requireObserver(t, func() (adapter.Implementation, error) {
				return NewSystemd(supportedProtocol, testPins(), func(context.Context) error {
					t.Fatal("unbound request reached the inspection callback")
					return nil
				})
			})
			request := requestFor(unitAction, testUnitInput())
			test.change(&request)
			assertInvocationError(t, unit, t.Context(), request, test.want)
		})
	}
}

func changeInput(old, replacement string) func(*adapter.InvokeRequest) {
	return func(r *adapter.InvokeRequest) {
		r.Params.Input = json.RawMessage(strings.Replace(string(r.Params.Input), old, replacement, 1))
	}
}

func assertInvocationError(t *testing.T, implementation adapter.Implementation, ctx context.Context, request adapter.InvokeRequest, want string) {
	t.Helper()
	response, err := implementation.Invoke(ctx, request)
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if response.Result.Output != nil || response.ID != "" {
		t.Fatalf("refusal returned observation data: %+v", response)
	}
}

func TestPaperObserverRejectsUnboundTargetsBeforeReading(t *testing.T) {
	game := requireObserver(t, func() (adapter.Implementation, error) {
		return NewPaper(supportedProtocol, testPins(), map[string]string{"paper": testDigest}, func(context.Context) (map[string]string, error) {
			t.Fatal("unbound request reached the Paper callback")
			return nil, nil
		})
	})
	for name, change := range map[string]func(*adapter.InvokeRequest){
		"release":      changeInput("paper-1.21.1", "paper-1.20.1"),
		"guest":        changeInput("pve-stage/410", "pve-stage/411"),
		"hosting":      changeInput("hosting.proxmox", "hosting.other"),
		"server":       changeInput("paper-stage", "other-stage"),
		"environment":  changeInput(`"environment_id":"staging"`, `"environment_id":"testing"`),
		"alternate ID": changeInput("release_id", "release_ID"),
	} {
		t.Run(name, func(t *testing.T) {
			request := requestFor(gameAction, testGameInput())
			change(&request)
			assertInvocationError(t, game, t.Context(), request, "staging observer input does not match the configured target")
		})
	}
}

func TestObservationHonorsDeadlineAndCancellation(t *testing.T) {
	request := requestFor(unitAction, testUnitInput())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := time.Now()
	calls := 0
	unit := requireObserver(t, func() (adapter.Implementation, error) {
		return NewSystemd(supportedProtocol, testPins(), func(call context.Context) error {
			calls++
			deadline, ok := call.Deadline()
			if !ok || deadline.After(started.Add(maxObservationTime+time.Second)) {
				t.Fatalf("callback received an unbounded context: %v", deadline)
			}
			cancel()
			return nil
		})
	})
	assertInvocationError(t, unit, ctx, request, errObservationExpired.Error())
	assertInvocationError(t, unit, ctx, request, errObservationExpired.Error())
	assertInvocationError(t, unit, nil, request, errObservationExpired.Error())
	if calls != 1 {
		t.Fatalf("inspections = %d, want one before cancellation", calls)
	}
}

func TestObserverRedactsBackendFailures(t *testing.T) {
	backend := errors.New("private backend detail")
	unit := requireObserver(t, func() (adapter.Implementation, error) {
		return NewSystemd(supportedProtocol, testPins(), func(context.Context) error { return backend })
	})
	game := requireObserver(t, func() (adapter.Implementation, error) {
		return NewPaper(supportedProtocol, testPins(), map[string]string{"paper": testDigest}, func(context.Context) (map[string]string, error) {
			return nil, backend
		})
	})
	assertInvocationError(t, unit, t.Context(), requestFor(unitAction, testUnitInput()), "staging systemd inspection failed")
	assertInvocationError(t, game, t.Context(), requestFor(gameAction, testGameInput()), "staging Paper observation failed")
}
