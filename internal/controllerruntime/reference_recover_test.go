package controllerruntime

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

const recoverTestProxy = "integration.velocity"

// referenceRecoverTestProfile is a reference profile behind one proxy backend
// with a recover block configured but not yet bound.
func referenceRecoverTestProfile() referenceProfile {
	profile := referenceBackupTestProfile()
	profile.server.Network = &config.ServerNetwork{JoinMode: "proxy", Proxy: recoverTestProxy,
		Backends: []config.NetworkBackend{{ID: recoverBackend, AddressMode: "instance_ip", Port: 25565}}}
	profile.server.Lifecycle.Reference.Recover = &config.ReferenceRecover{
		HealthCheckIDs: []string{recoverHealthCheck}, GracePeriodSeconds: 30, MaxAttempts: 2, Window: "6h", Cooldown: "30m",
	}
	return profile
}

func recoverTestConfig(servers ...config.ServerProfile) config.Config {
	value := config.Config{Servers: servers}
	value.Controller.Defaults.OperationTimeout = "1m"
	return value
}

// referenceRecoverRuntime registers the adapters recovery needs, leaving out
// the capability named omit and applying each change to the added ones.
func referenceRecoverRuntime(t *testing.T, omit string, changes ...func(*adapter.Capability)) *Runtime {
	t.Helper()
	runtime := referenceGameRuntime(t, func(c adapter.Capability) bool { return c.Name != omit })
	version := runtime.Schemas.ProtocolVersion()
	execution := referenceDescriptor(referenceExecution, version)
	proxy := adapter.Descriptor{AdapterID: recoverTestProxy, Category: adapter.CategoryIntegration, DisplayName: "Scripted proxy",
		ImplementationVersion: "test-1", ProtocolVersions: []string{version}, ContractVersions: []string{"1"}, RequiredPermissions: []string{}}
	prefix := "urn:gameserver-controller:" + version + ":integrations:"
	for _, row := range []struct {
		name, schema string
		mutating     bool
	}{
		{"integration.proxy.backend.inspect", "proxy-backend-inspect", false},
		{"integration.proxy.backend.register", "proxy-backend-register", true},
		{"integration.proxy.backend.drain", "proxy-backend-drain", true},
		{"integration.proxy.backend.unregister", "proxy-backend-unregister", true},
		{"integration.proxy.cohort.inspect", "proxy-cohort-inspect", false},
		{"integration.proxy.session.inspect", "proxy-session-inspect", false},
	} {
		proxy.Capabilities = append(proxy.Capabilities, adapter.Capability{Name: row.name, Version: "1", Mutating: row.mutating,
			RequiredPermissions: []string{}, InputSchemaURI: prefix + row.schema + "-input", OutputSchemaURI: prefix + row.schema + "-output"})
	}
	proxy.Capabilities = append(proxy.Capabilities, adapter.Capability{Name: "integration.velocity.players.transfer", Version: "1", Mutating: true,
		RequiredPermissions: []string{}, InputSchemaURI: prefix + "velocity-player-transfer-request", OutputSchemaURI: prefix + "velocity-player-transfer-result"})
	for _, descriptor := range []adapter.Descriptor{execution, proxy} {
		descriptor.Capabilities = slices.DeleteFunc(descriptor.Capabilities, func(c adapter.Capability) bool { return c.Name == omit })
		for _, change := range changes {
			for i := range descriptor.Capabilities {
				change(&descriptor.Capabilities[i])
			}
		}
		if err := runtime.Registry.Register(fakeadapter.New(descriptor)); err != nil {
			t.Fatal(err)
		}
	}
	runtime.adapterEnvironments[recoverTestProxy] = referenceEnvironment
	return runtime
}

func TestReferenceRecoverBindsTheConfiguredProfile(t *testing.T) {
	profile := referenceRecoverTestProfile()
	if err := profile.bindReferenceRecover(referenceRecoverRuntime(t, ""), recoverTestConfig(profile.server)); err != nil {
		t.Fatal(err)
	}
	want := &workflow.ServerRecoverProfile{
		GameAdapterID: referenceGame, ExecutionAdapterID: referenceExecution, ProxyAdapterID: recoverTestProxy,
		GameReleaseID: referenceRelease, UnitRef: profile.provision.UnitRef, BackendID: recoverBackend,
		HealthCheckIDs: []string{recoverHealthCheck}, ReadinessCheckSetID: referenceReadinessSet,
		RequiredChecks: profile.provision.RequiredChecks, GracePeriodSeconds: 30,
		Budget: store.RecoveryBudgetPolicy{MaxAttempts: 2, Window: 6 * time.Hour, Cooldown: 30 * time.Minute},
	}
	if !reflect.DeepEqual(profile.recover, want) {
		t.Fatalf("recover profile = %+v, want %+v", profile.recover, want)
	}

	without := referenceRecoverTestProfile()
	without.server.Lifecycle.Reference.Recover = nil
	if err := without.bindReferenceRecover(nil, config.Config{}); err != nil || without.recover != nil {
		t.Fatalf("without a recover block: recover %+v, %v", without.recover, err)
	}
}

func TestReferenceRecoverRefusesAnUnsafeBinding(t *testing.T) {
	const missingProxy = "server reference-paper cannot be planned: its network profile needs proxy "
	for _, tc := range []struct {
		name, omit, want string
		change           func(*Runtime, *config.Config)
	}{
		{"no health check", "game.health.check", `reference adapter "game.paper" lacks compatible game.health.check`, nil},
		{"no restart", "execution.unit.restart", `reference adapter "execution.reference" lacks compatible execution.unit.restart`, nil},
		{"no drain", "integration.proxy.backend.drain", missingProxy + "integration.proxy.backend.drain", nil},
		{"proxy in another environment", "", missingProxy + TransferRequirement + ", proxy integration.proxy.backend.drain, proxy integration.proxy.backend.inspect, " +
			"proxy integration.proxy.backend.register, proxy integration.proxy.backend.unregister, proxy integration.proxy.cohort.inspect, " +
			"proxy integration.proxy.session.inspect",
			func(r *Runtime, _ *config.Config) { r.adapterEnvironments[recoverTestProxy] = "production" }},
		{"shared backend", "", `recover requires its own proxy backend; server other also uses backend "paper-main"`,
			func(_ *Runtime, value *config.Config) {
				other := value.Servers[0]
				other.ID = "other"
				value.Servers = append(value.Servers, other)
			}},
		{"grace as long as the timeout", "", "recover grace_period_seconds must be shorter than controller.defaults.operation_timeout",
			func(_ *Runtime, value *config.Config) { value.Controller.Defaults.OperationTimeout = "30s" }},
		{"bad timeout", "", "controller.defaults.operation_timeout is invalid",
			func(_ *Runtime, value *config.Config) { value.Controller.Defaults.OperationTimeout = "soon" }},
		{"bad window", "", "recover window and cooldown are invalid",
			func(_ *Runtime, value *config.Config) { value.Servers[0].Lifecycle.Reference.Recover.Window = "soon" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime, profile := referenceRecoverRuntime(t, tc.omit), referenceRecoverTestProfile()
			value := recoverTestConfig(profile.server)
			if tc.change != nil {
				tc.change(runtime, &value)
			}
			if err := profile.bindReferenceRecover(runtime, value); err == nil || err.Error() != tc.want || profile.recover != nil {
				t.Fatalf("bind = %v with recover %+v, want %q", err, profile.recover, tc.want)
			}
		})
	}
}

// TestReferenceRecoverAllowsUnrelatedBackends keeps the shared-backend rule to
// the same proxy and the same backend ID.
func TestReferenceRecoverAllowsUnrelatedBackends(t *testing.T) {
	network := func(proxy, backend string) *config.ServerNetwork {
		return &config.ServerNetwork{Proxy: proxy, Backends: []config.NetworkBackend{{ID: backend}}}
	}
	servers := []config.ServerProfile{{ID: "self", Network: network("p", "b")}, {ID: "no-network"},
		{ID: "other-proxy", Network: network("q", "b")}, {ID: "other-backend", Network: network("p", "c")}}
	if err := checkRecoverBackendUnshared(config.Config{Servers: servers}, "self", "p", "b"); err != nil {
		t.Fatal(err)
	}
}

func TestReferenceJoinMode(t *testing.T) {
	const (
		needsNone  = "reference lifecycle requires join mode none"
		needsProxy = "recover requires join mode proxy with exactly one backend"
	)
	proxied := referenceRecoverTestProfile().server
	for _, tc := range []struct {
		name    string
		recover bool
		change  func(*config.ServerNetwork) *config.ServerNetwork
		want    string
	}{
		{"recovery behind one backend", true, func(n *config.ServerNetwork) *config.ServerNetwork { return n }, ""},
		{"recovery without a network", true, func(*config.ServerNetwork) *config.ServerNetwork { return nil }, needsProxy},
		{"recovery with two backends", true, func(n *config.ServerNetwork) *config.ServerNetwork {
			n.Backends = append(n.Backends, config.NetworkBackend{ID: "second"})
			return n
		}, needsProxy},
		{"no recovery, no network", false, func(*config.ServerNetwork) *config.ServerNetwork { return nil }, ""},
		{"no recovery behind a proxy", false, func(n *config.ServerNetwork) *config.ServerNetwork { return n }, needsNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, reference, network := proxied, *proxied.Lifecycle.Reference, *proxied.Network
			if !tc.recover {
				reference.Recover = nil
			}
			network.Backends = slices.Clone(network.Backends)
			server.Lifecycle.Reference, server.Network = &reference, tc.change(&network)
			got := ""
			if err := checkReferenceJoinMode(server); err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Fatalf("join mode check = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestReferenceRecoverRecordedStepsKeepTheirPins changes one pinned value at a
// time. A recorded plan for anything but the configured deployment is refused.
func TestReferenceRecoverRecordedStepsKeepTheirPins(t *testing.T) {
	profile := referenceRecoverTestProfile()
	if err := profile.bindReferenceRecover(referenceRecoverRuntime(t, ""), recoverTestConfig(profile.server)); err != nil {
		t.Fatal(err)
	}
	server := store.LogicalServer{ServerID: referenceServer, EnvironmentID: referenceEnvironment, InstanceRef: referenceJSON(t, referenceInstance())}
	record := store.OperationRecord{OperationType: "server.recover"}
	pins := profile.referenceRecoverPins(server)
	for capability, fields := range pins {
		record.Steps = append(record.Steps, store.OperationStep{CapabilityName: capability, Input: referenceJSON(t, fields)})
	}
	if err := profile.checkRecordedRecover(server, record); err != nil {
		t.Fatalf("exact recorded recovery was refused: %v", err)
	}
	for index, step := range record.Steps {
		for field := range pins[step.CapabilityName] {
			changed := record
			changed.Steps = slices.Clone(record.Steps)
			changed.Steps[index].Input = referenceJSON(t, withChangedField(pins[step.CapabilityName], field))
			want := "recorded " + step.CapabilityName + " input does not match the configured reference deployment"
			if err := profile.checkRecordedRecover(server, changed); err == nil || err.Error() != want {
				t.Fatalf("changed %s.%s = %v, want %q", step.CapabilityName, field, err, want)
			}
		}
	}
	extra := store.OperationRecord{Steps: []store.OperationStep{{CapabilityName: "hosting.instance.destroy", Input: []byte(`{}`)}}}
	if err := profile.checkRecordedRecover(server, extra); err == nil {
		t.Fatal("an unpinned capability was accepted")
	}
	profile.recover = nil
	if err := profile.checkRecordedRecover(server, record); !errors.Is(err, ErrUnsupportedOperation) {
		t.Fatalf("recorded recovery without the block = %v, want ErrUnsupportedOperation", err)
	}
}

// TestReferenceRecoverPinsEveryRecordedInput names every pinned input, so
// dropping one is noticed.
func TestReferenceRecoverPinsEveryRecordedInput(t *testing.T) {
	profile := referenceProfile{recover: &workflow.ServerRecoverProfile{}}
	pinned := map[string][]string{}
	for capability, fields := range profile.referenceRecoverPins(store.LogicalServer{}) {
		pinned[capability] = slices.Sorted(maps.Keys(fields))
	}
	want := map[string][]string{
		"hosting.instance.inspect":           {"instance_ref"},
		"game.health.check":                  {"game_release_id", "instance_ref", "required_check_ids"},
		"execution.unit.inspect":             {"unit_ref"},
		"integration.proxy.backend.drain":    {"target"},
		"game.save.request":                  {"release_id", "target"},
		"execution.unit.restart":             {"force", "grace_period_seconds", "release_id", "target", "unit_ref"},
		"game.readiness.check":               {"game_release_id", "instance_ref", "readiness_check_set_id", "required_checks"},
		"integration.proxy.backend.register": {"target"},
	}
	if !reflect.DeepEqual(pinned, want) {
		t.Fatalf("pins = %v, want %v", pinned, want)
	}
}

// TestReferenceRecoverRefusesAReadOnlyDrain requires the proxy to declare the
// drain as a change, so the engine never treats a drain as repeatable.
func TestReferenceRecoverRefusesAReadOnlyDrain(t *testing.T) {
	profile, runtime := referenceRecoverTestProfile(), referenceRecoverRuntime(t, "", func(c *adapter.Capability) {
		c.Mutating = c.Mutating && c.Name != "integration.proxy.backend.drain"
	})
	err := profile.bindReferenceRecover(runtime, recoverTestConfig(profile.server))
	if want := `reference adapter "integration.velocity" lacks compatible integration.proxy.backend.drain`; err == nil || err.Error() != want {
		t.Fatalf("bind with a read-only drain = %v, want %q", err, want)
	}
}

// TestReferenceRecoverRefusesABackendSharedThroughAnotherAdapter configures
// two adapters. They reach the same proxy exactly when they name the same
// proxy instance, whatever their bridge URLs are.
func TestReferenceRecoverRefusesABackendSharedThroughAnotherAdapter(t *testing.T) {
	velocity := func(id, instance string) config.AdapterProfile {
		return config.AdapterProfile{ID: id, Settings: &VelocitySettings{BridgeURL: "https://" + id + ".example", ProxyInstanceID: instance}}
	}
	network := func(proxy string) *config.ServerNetwork {
		return &config.ServerNetwork{Proxy: proxy, Backends: []config.NetworkBackend{{ID: "b"}}}
	}
	for instance, want := range map[string]string{
		"proxy-1": `recover requires its own proxy backend; server other also uses backend "b"`,
		"proxy-2": "",
	} {
		value := config.Config{Adapters: []config.AdapterProfile{velocity("p", "proxy-1"), velocity("q", instance)},
			Servers: []config.ServerProfile{{ID: "self", Network: network("p")}, {ID: "other", Network: network("q")}}}
		got := ""
		if err := checkRecoverBackendUnshared(value, "self", "p", "b"); err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("second adapter on %s: %q, want %q", instance, got, want)
		}
	}
}

func withChangedField(fields map[string]any, name string) map[string]any {
	changed := maps.Clone(fields)
	changed[name] = "changed"
	return changed
}

func TestReferenceProxyStepsNeedTheRecoverBlock(t *testing.T) {
	profile := referenceRecoverTestProfile()
	step := store.OperationStep{CapabilityName: "integration.proxy.backend.drain", AdapterID: recoverTestProxy}
	if profile.allowsStepAdapter(step) {
		t.Fatal("a proxy step is allowed without a bound recover block")
	}
	profile.recover = &workflow.ServerRecoverProfile{ProxyAdapterID: recoverTestProxy}
	other := step
	other.AdapterID = "integration.other"
	if !profile.allowsStepAdapter(step) || profile.allowsStepAdapter(other) {
		t.Fatal("proxy steps must be allowed only on the configured proxy adapter")
	}
}

// TestReferenceRecoverLargestBudgetIsAccepted binds the largest limits that
// configuration allows, so a valid file never yields a budget the store refuses.
func TestReferenceRecoverLargestBudgetIsAccepted(t *testing.T) {
	profile := referenceRecoverTestProfile()
	settings := profile.server.Lifecycle.Reference.Recover
	settings.MaxAttempts, settings.Window, settings.Cooldown = 10, "168h", "168h"
	if err := profile.bindReferenceRecover(referenceRecoverRuntime(t, ""), recoverTestConfig(profile.server)); err != nil {
		t.Fatal(err)
	}
	if !profile.recover.Budget.Valid() {
		t.Fatalf("budget %+v is refused by the store", profile.recover.Budget)
	}
}

// TestReferenceRecoverRefusesABackendOfAWakeRoute covers wake servers, whose
// backend is configured on the proxy adapter and not on the server.
func TestReferenceRecoverRefusesABackendOfAWakeRoute(t *testing.T) {
	const shared = `recover requires its own proxy backend; server sleeper also uses backend "b"`
	for _, tc := range []struct{ name, instance, backend, want string }{
		{"same proxy and backend", "proxy-1", "b", shared},
		{"another backend", "proxy-1", "c", ""},
		{"another proxy", "proxy-2", "b", ""},
	} {
		value := config.Config{Adapters: []config.AdapterProfile{
			{ID: "p", Settings: &VelocitySettings{ProxyInstanceID: "proxy-1"}},
			{ID: "q", Settings: &VelocitySettings{ProxyInstanceID: tc.instance, Wake: &VelocityWakeSettings{ServerID: "sleeper", BackendID: tc.backend}}},
		}}
		got := ""
		if err := checkRecoverBackendUnshared(value, "self", "p", "b"); err != nil {
			got = err.Error()
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
