package stagingattach

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

const (
	guestTestUnitCapability = "execution.unit.inspect"
	guestTestGameCapability = "game.validate_installation"
	guestTestDigest         = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	guestTestPluginDigest   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	guestTestUnitRef        = `{"adapter_id":"execution.staging","environment_id":"stage","resource_kind":"systemd-unit","external_id":"paper.service"}`
	guestTestTarget         = `{"server_id":"server-stage","environment_id":"stage","instance_ref":{"adapter_id":"hosting.proxmox-stage","environment_id":"stage","resource_kind":"instance","external_id":"node-test/204"}}`
)

func TestVerifyGuestCompletedReadOnlyEvidence(t *testing.T) {
	fixture := newGuestTestFixture(t)
	unit, game := fixture.registerAdapters(t)
	scriptGuestProbe(t, unit, guestTestUnitCapability, fixture.unitReply)
	scriptGuestProbe(t, game, guestTestGameCapability, fixture.gameReply)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := VerifyGuest(ctx, fixture.registry, fixture.pins); err != nil {
		t.Fatal(err)
	}
	gotUnit := assertGuestRead(t, unit, guestTestUnitCapability, `{"unit_ref":`+guestTestUnitRef+`}`)
	gotGame := assertGuestRead(t, game, guestTestGameCapability, `{"target":`+guestTestTarget+`,"release_id":"release-stage"}`)
	if gotUnit.CorrelationID != gotGame.CorrelationID || gotUnit.RequestID == gotGame.RequestID {
		t.Fatal("guest reads require a shared correlation ID and distinct request IDs")
	}
	deadline, _ := ctx.Deadline()
	if !gotUnit.Deadline.Equal(deadline) || !gotGame.Deadline.Equal(deadline) {
		t.Fatal("guest reads must honor the caller's shorter deadline")
	}
}

func TestVerifyGuestRefusesWrongCapabilitiesBeforeDispatch(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*guestTestFixture)
		want    string
	}{
		{"wrong execution adapter", func(f *guestTestFixture) { f.pins.ExecutionAdapterID = "execution.other" }, guestTestUnitCapability},
		{"wrong game adapter", func(f *guestTestFixture) { f.pins.GameAdapterID = "game.other" }, guestTestGameCapability},
		{"wrong category", func(f *guestTestFixture) {
			f.gameDescriptor.Category = adapter.CategoryStorage
			f.gameDescriptor.Capabilities[0].Name = "storage.other"
		}, guestTestGameCapability},
		{"wrong execution capability", func(f *guestTestFixture) { f.unitDescriptor.Capabilities[0].Name = "execution.other" }, guestTestUnitCapability},
		{"wrong execution version", func(f *guestTestFixture) { f.unitDescriptor.Capabilities[0].Version = "1" }, guestTestUnitCapability},
		{"wrong game version", func(f *guestTestFixture) { f.gameDescriptor.Capabilities[0].Version = "2" }, guestTestGameCapability},
		{"mutating execution capability", func(f *guestTestFixture) { f.unitDescriptor.Capabilities[0].Mutating = true }, guestTestUnitCapability},
		{"mutating game capability", func(f *guestTestFixture) { f.gameDescriptor.Capabilities[0].Mutating = true }, guestTestGameCapability},
		{"wrong unit schema", func(f *guestTestFixture) {
			f.unitDescriptor.Capabilities[0].InputSchemaURI = f.unitDescriptor.Capabilities[0].OutputSchemaURI
		}, guestTestUnitCapability},
		{"wrong game schema", func(f *guestTestFixture) {
			f.gameDescriptor.Capabilities[0].OutputSchemaURI = f.gameDescriptor.Capabilities[0].InputSchemaURI
		}, guestTestGameCapability},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newGuestTestFixture(t)
			tt.prepare(&fixture)
			unit, game := fixture.registerAdapters(t)
			err := VerifyGuest(context.Background(), fixture.registry, fixture.pins)
			assertGuestError(t, err, "guest verification requires the exact read-only "+tt.want+" capability")
			if len(unit.Calls()) != 0 || len(game.Calls()) != 0 {
				t.Fatal("guest reads dispatched before both capability contracts were verified")
			}
		})
	}
}

func TestVerifyGuestRejectsUnboundUnitEvidence(t *testing.T) {
	const (
		badResponse = "execution.unit.inspect did not return a valid completed observation"
		badBinding  = "guest unit observation does not match the pinned unit, target, and release"
		badState    = "guest unit inspection did not freshly confirm a stopped unit"
	)
	tests := []struct {
		name   string
		change func(*fakeadapter.Reply)
		want   string
	}{
		{"wrong response ID", func(r *fakeadapter.Reply) { r.ResponseID = "wrong-request" }, badResponse},
		{"untrusted adapter diagnostic", func(r *fakeadapter.Reply) { r.Err = errors.New("diagnostic detail must be redacted") }, badResponse},
		{"unknown outcome", func(r *fakeadapter.Reply) { r.Outcome = adapter.OutcomeUnknown }, badResponse},
		{"accepted outcome", func(r *fakeadapter.Reply) { r.Outcome = adapter.OutcomeAccepted }, badResponse},
		{"invalid schema", replaceGuestOutput(`"state":"stopped"`, `"state":"unrecognized"`), badResponse},
		{"duplicate JSON key", replaceGuestOutput(`"state":"stopped"`, `"state":"stopped","state":"running"`), badResponse},
		{"wrong unit", replaceGuestOutput("paper.service", "other.service"), badBinding},
		{"wrong host", replaceGuestOutput("node-test/204", "node-test/205"), badBinding},
		{"wrong logical server", replaceGuestOutput("server-stage", "server-other"), badBinding},
		{"wrong release", replaceGuestOutput("release-stage", "release-other"), badBinding},
		{"missing target", replaceGuestOutput(`"target":`+guestTestTarget+`,`, ""), badBinding},
		{"running", replaceGuestOutput(`"state":"stopped"`, `"state":"running"`), badState},
		{"unknown state", replaceGuestOutput(`"state":"stopped"`, `"state":"unknown"`), badState},
		{"stale envelope", func(r *fakeadapter.Reply) { r.ObservedAt = r.ObservedAt.Add(-time.Minute) }, badResponse},
		{"future envelope", func(r *fakeadapter.Reply) { r.ObservedAt = r.ObservedAt.Add(time.Minute) }, badResponse},
		{"stale observation", shiftGuestObservation(-time.Minute), badState},
		{"future observation", shiftGuestObservation(time.Minute), badState},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newGuestTestFixture(t)
			unit, game := fixture.registerAdapters(t)
			tt.change(&fixture.unitReply)
			scriptGuestProbe(t, unit, guestTestUnitCapability, fixture.unitReply)
			err := VerifyGuest(context.Background(), fixture.registry, fixture.pins)
			assertGuestError(t, err, tt.want)
			if len(unit.Calls()) != 1 || len(game.Calls()) != 0 {
				t.Fatal("failed unit observation must halt verification before the game call")
			}
		})
	}
}

func TestVerifyGuestRejectsUnboundInstallationEvidence(t *testing.T) {
	const (
		badResponse = "game.validate_installation did not return a valid completed observation"
		badBinding  = "guest installation observation does not match the pinned target and release"
		badState    = "guest installation validation did not freshly confirm a valid release"
		badSet      = "guest installation does not verify the exact pinned release artifacts"
	)
	first := guestArtifactJSON("jar", guestTestDigest, guestTestDigest)
	second := guestArtifactJSON("plugin", guestTestPluginDigest, guestTestPluginDigest)
	additional := guestArtifactJSON("extra", guestTestPluginDigest, guestTestPluginDigest)

	tests := []struct {
		name   string
		change func(*fakeadapter.Reply)
		want   string
	}{
		{"wrong response ID", func(r *fakeadapter.Reply) { r.ResponseID = "wrong-request" }, badResponse},
		{"unknown outcome", func(r *fakeadapter.Reply) { r.Outcome = adapter.OutcomeUnknown }, badResponse},
		{"stale envelope", func(r *fakeadapter.Reply) { r.ObservedAt = r.ObservedAt.Add(-time.Minute) }, badResponse},
		{"wrong host adapter", replaceGuestOutput("hosting.proxmox-stage", "hosting.other"), badBinding},
		{"wrong instance kind", replaceGuestOutput(`"resource_kind":"instance"`, `"resource_kind":"other"`), badBinding},
		{"wrong environment", replaceGuestOutput(`"environment_id":"stage"`, `"environment_id":"other"`), badBinding},
		{"wrong release", replaceGuestOutput("release-stage", "release-other"), badBinding},
		{"unknown validation", replaceGuestOutput(`"validation_result":"valid"`, `"validation_result":"unknown"`), badState},
		{"future observation", shiftGuestObservation(time.Minute), badState},
		{"omitted artifact", replaceGuestOutput(","+second, ""), badSet},
		{"extra artifact", replaceGuestOutput(second, second+","+additional), badSet},
		{"unpinned artifact", replaceGuestOutput(second, additional), badSet},
		{"duplicate artifact ID", replaceGuestOutput(second, first), badSet},
		{"wrong expected digest", replaceGuestOutput(first, guestArtifactJSON("jar", guestTestPluginDigest, guestTestDigest)), badSet},
		{"wrong observed digest", replaceGuestOutput(first, guestArtifactJSON("jar", guestTestDigest, guestTestPluginDigest)), badSet},
		{"claimed valid with unverified artifact", replaceGuestOutput(`"result":"verified"`, `"result":"unknown"`), badResponse},
		{"wrong checksum algorithm", replaceGuestOutput(`"algorithm":"sha256"`, `"algorithm":"sha1"`), badResponse},
		{"missing checksum", replaceGuestOutput(`,"observed_checksum":{"algorithm":"sha256","digest":"`+guestTestDigest+`"}`, ""), badResponse},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newGuestTestFixture(t)
			unit, game := fixture.registerAdapters(t)
			tt.change(&fixture.gameReply)
			scriptGuestProbe(t, unit, guestTestUnitCapability, fixture.unitReply)
			scriptGuestProbe(t, game, guestTestGameCapability, fixture.gameReply)
			err := VerifyGuest(context.Background(), fixture.registry, fixture.pins)
			assertGuestError(t, err, tt.want)
		})
	}
}

func TestVerifyGuestRejectsInvalidPinsAndCancellationBeforeDispatch(t *testing.T) {
	fixture := newGuestTestFixture(t)
	unit, game := fixture.registerAdapters(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assertGuestError(t, VerifyGuest(ctx, fixture.registry, fixture.pins), "execution.unit.inspect did not return a valid completed observation")
	assertGuestError(t, VerifyGuest(context.Background(), nil, fixture.pins), "guest verification requires a context and adapter registry")

	oversized := make(map[string]string)
	for i := range 257 {
		oversized[fmt.Sprint(i)] = guestTestDigest
	}
	for _, pins := range []map[string]string{
		nil, {"": guestTestDigest}, {"jar": "short"}, {"jar": strings.Repeat("Z", 64)}, oversized,
	} {
		fixture.pins.Artifacts = pins
		err := VerifyGuest(context.Background(), fixture.registry, fixture.pins)
		assertGuestError(t, err, "guest verification requires pinned release artifact SHA-256 digests")
	}
	if len(unit.Calls()) != 0 || len(game.Calls()) != 0 {
		t.Fatal("invalid input or cancellation dispatched an adapter invocation")
	}
}

type guestTestFixture struct {
	registry       *adapter.Registry
	unitDescriptor adapter.Descriptor
	gameDescriptor adapter.Descriptor
	pins           GuestPins
	unitReply      fakeadapter.Reply
	gameReply      fakeadapter.Reply
}

var loadGuestTestSchemas = sync.OnceValues(schemaregistry.Load)

func newGuestTestFixture(t *testing.T) guestTestFixture {
	t.Helper()
	schemas, err := loadGuestTestSchemas()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := adapter.NewRegistry(schemas)
	if err != nil {
		t.Fatal(err)
	}
	fixture := guestTestFixture{
		registry: registry,
		pins: GuestPins{
			ServerID: "server-stage", EnvironmentID: "stage", HostingAdapterID: "hosting.proxmox-stage",
			ExecutionAdapterID: "execution.staging", GameAdapterID: "game.staging", InstanceID: "node-test/204",
			UnitID: "paper.service", ReleaseID: "release-stage",
			Artifacts: map[string]string{"jar": strings.ToUpper(guestTestDigest), "plugin": guestTestPluginDigest},
		},
	}
	fixture.unitDescriptor = guestTestDescriptor(fixture.pins.ExecutionAdapterID, adapter.CategoryExecution, schemas.ProtocolVersion(), adapter.Capability{
		Name: guestTestUnitCapability, Version: "2",
		InputSchemaURI:  "urn:gameserver-controller:" + schemas.ProtocolVersion() + ":execution:systemd-unit-inspect-input",
		OutputSchemaURI: "urn:gameserver-controller:" + schemas.ProtocolVersion() + ":execution:systemd-unit-inspect-output",
	})
	fixture.gameDescriptor = guestTestDescriptor(fixture.pins.GameAdapterID, adapter.CategoryGame, schemas.ProtocolVersion(), adapter.Capability{
		Name: guestTestGameCapability, Version: "1",
		InputSchemaURI:  "urn:gameserver-controller:" + schemas.ProtocolVersion() + ":game:validate-installation-input",
		OutputSchemaURI: "urn:gameserver-controller:" + schemas.ProtocolVersion() + ":game:validate-installation-output",
	})
	now := time.Now().UTC()
	observed := now.Format(time.RFC3339Nano)
	fixture.unitReply = fakeadapter.Reply{
		Outcome: adapter.OutcomeCompleted, ObservedAt: now,
		Output: json.RawMessage(`{"unit_ref":` + guestTestUnitRef + `,"target":` + guestTestTarget +
			`,"state":"stopped","release_ref":"release-stage","observed_at":"` + observed + `"}`),
	}
	fixture.gameReply = fakeadapter.Reply{
		Outcome: adapter.OutcomeCompleted, ObservedAt: now,
		Output: json.RawMessage(`{"target":` + guestTestTarget + `,"release_id":"release-stage","validation_result":"valid",` +
			`"artifact_results":[` + guestArtifactJSON("jar", guestTestDigest, guestTestDigest) + `,` +
			guestArtifactJSON("plugin", guestTestPluginDigest, guestTestPluginDigest) + `],"observed_at":"` + observed + `"}`),
	}
	return fixture
}

func guestTestDescriptor(id string, category adapter.Category, protocolVersion string, capability adapter.Capability) adapter.Descriptor {
	return adapter.Descriptor{
		AdapterID: id, Category: category, DisplayName: "scripted fake", ImplementationVersion: "test-1",
		ProtocolVersions: []string{protocolVersion}, ContractVersions: []string{"1"},
		RequiredPermissions: []string{}, Capabilities: []adapter.Capability{capability},
	}
}

func (f guestTestFixture) registerAdapters(t *testing.T) (*fakeadapter.Scripted, *fakeadapter.Scripted) {
	t.Helper()
	unit, game := fakeadapter.New(f.unitDescriptor), fakeadapter.New(f.gameDescriptor)
	for _, implementation := range []*fakeadapter.Scripted{unit, game} {
		if err := f.registry.Register(implementation); err != nil {
			t.Fatal(err)
		}
	}
	return unit, game
}

func replaceGuestOutput(old, replacement string) func(*fakeadapter.Reply) {
	return func(reply *fakeadapter.Reply) {
		reply.Output = json.RawMessage(strings.ReplaceAll(string(reply.Output), old, replacement))
	}
}

func shiftGuestObservation(delta time.Duration) func(*fakeadapter.Reply) {
	return func(reply *fakeadapter.Reply) {
		replaceGuestOutput(reply.ObservedAt.Format(time.RFC3339Nano), reply.ObservedAt.Add(delta).Format(time.RFC3339Nano))(reply)
	}
}

func guestArtifactJSON(id, expected, observed string) string {
	return `{"artifact_id":"` + id + `","result":"verified","expected_checksum":{"algorithm":"sha256","digest":"` +
		expected + `"},"observed_checksum":{"algorithm":"sha256","digest":"` + observed + `"}}`
}

func scriptGuestProbe(t *testing.T, implementation *fakeadapter.Scripted, capability string, reply fakeadapter.Reply) {
	t.Helper()
	if err := implementation.SetScript(capability, reply); err != nil {
		t.Fatal(err)
	}
}

func assertGuestRead(t *testing.T, implementation *fakeadapter.Scripted, capability, input string) adapter.RequestContext {
	t.Helper()
	calls := implementation.Calls()
	if len(calls) != 1 {
		t.Fatalf("got %d %s invocations, want 1", len(calls), capability)
	}
	call := calls[0]
	if call.Params.Capability != capability || string(call.Params.Input) != input {
		t.Fatalf("incorrect invocation %s %s", call.Params.Capability, call.Params.Input)
	}
	scope := call.Params.RequestContext
	assertGuestReadScope(t, scope, call.ID)
	return scope
}

func assertGuestReadScope(t *testing.T, scope adapter.RequestContext, requestID string) {
	t.Helper()
	if scope.ServerID != "server-stage" || scope.EnvironmentID != "stage" || scope.RequestID != requestID {
		t.Fatal("guest request omitted its server, environment, or request binding")
	}
	if len(scope.SecretRefs) != 0 || len(scope.StreamTransfers) != 0 {
		t.Fatal("guest reads cannot carry secret or stream references")
	}
	if scope.OperationID != "" || scope.StepID != "" || scope.IdempotencyKey != "" {
		t.Fatal("guest reads cannot carry mutation context")
	}
}

func assertGuestError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("VerifyGuest returned %v, want %q", err, want)
	}
}
