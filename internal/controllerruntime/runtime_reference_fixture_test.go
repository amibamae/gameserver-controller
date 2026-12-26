package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/adapterprocess"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

const (
	referenceServer       = "reference-paper"
	referenceEnvironment  = "staging"
	referenceHosting      = "hosting.reference"
	referenceExecution    = "execution.reference"
	referenceGame         = "game.paper"
	referenceStorage      = "storage.reference"
	referenceRelease      = "paper-reference-1"
	referenceUnit         = "paper-reference.service"
	referenceReadinessSet = "paper.reference:checks-v1"
	referenceCheck        = "paper.world-loaded"
	referenceVM           = "vm-reference-1"
	referenceAdapterEnv   = "GSC_REFERENCE_TEST_ADAPTER"
	referenceDirectoryEnv = "GSC_REFERENCE_TEST_DIRECTORY"
	referencePauseEnv     = "GSC_REFERENCE_TEST_PAUSE_CREATE"
	referenceVMLedger     = "provider-vm.json"
	referenceVMDestroyed  = "provider-vm-destroyed.json"
	// referenceVMState, when present, holds the state hosting.instance.inspect
	// reports for the live VM, such as "stopped" or "unknown".
	referenceVMState = "provider-vm-state.json"
	// referenceVMReplaced holds the ID of the VM created after a destroy.
	referenceVMReplaced   = "provider-vm-replaced.json"
	referenceReplacement  = "vm-reference-2"
	referenceHoldReply    = "hold-reply.json"
	referenceHeldApplied  = "held-reply-applied.json"
	referenceHeldReleased = "held-reply-released.json"
	referenceReleaseFile  = "release-create"
	referenceProviderExit = "provider-exited.json"
	// referenceInstallReplyFile, when present, holds members that replace the
	// fixture game.install reply, so a test can script a contradictory result.
	referenceInstallReplyFile = "install-reply.json"
)

// referenceChildRace stops a -race build of a scripted adapter child from
// sleeping for the race runtime's default 1s before it exits. The controller
// closes its adapters one at a time, so that sleep alone cost about 3s per
// controller shutdown. Races in the child are still reported when detected;
// the parent test binary keeps its own GORACE settings.
const referenceChildRace = "GORACE=atexit_sleep_ms=0"

type referenceDocument = map[string]any

type referenceFixtureCapability struct {
	name, schema, output, version string
	mutating                      bool
}

var referenceCapabilities = map[string][]referenceFixtureCapability{
	referenceHosting: {
		{"hosting.instance.create", "hosting:instance-create", "", "1", true},
		{"hosting.instance.find_by_resource_key", "hosting:instance-find-by-resource-key", "", "1", false},
		{"hosting.instance.wait", "hosting:instance-wait", "", "1", false},
		{"hosting.instance.inspect", "hosting:instance-inspect", "", "1", false},
		{"hosting.bootstrap.deliver", "hosting:bootstrap-deliver", "hosting:bootstrap-execution-output", "1", true},
		{"hosting.bootstrap.inspect", "hosting:bootstrap-inspect", "hosting:bootstrap-execution-output", "1", false},
		{"hosting.instance.destroy", "hosting:instance-destroy", "", "1", true},
	},
	referenceExecution: {
		{"execution.unit.create", "execution:systemd-unit-create", "", "1", true},
		{"execution.unit.start", "execution:systemd-unit-start", "", "1", true},
		{"execution.unit.inspect", "execution:systemd-unit-inspect", "", "2", false},
		{"execution.unit.graceful_stop", "execution:systemd-unit-graceful-stop", "", "1", true},
		{"execution.unit.restart", "execution:systemd-unit-restart", "", "1", true},
	},
	referenceGame: {
		{"game.install", "game:install", "", "1", true},
		{"game.readiness.check", "game:readiness-check", "", "2", false},
		{"game.save.request", "game:save-request", "", "1", true},
		{"game.health.check", "game:health-check", "", "1", false},
		{"game.data.describe", "game:data-describe", "", "1", false},
		{"game.backup.prepare", "game:backup-prepare", "", "1", true},
		{"game.backup.capture", "game:backup-capture", "", "1", true},
		{"game.backup.validate", "game:backup-validate", "", "1", false},
		{"game.compatibility.check", "game:compatibility-check", "", "1", false},
		{"game.restore", "game:restore", "", "1", true},
		{"game.restore.inspect", "game:restore-inspect", "game:restore-output", "1", false},
	},
	referenceStorage: {
		{"storage.object.put", "storage:object-put", "", "1", true},
		{"storage.object.get", "storage:object-get", "", "1", false},
	},
}

func referenceCheckSet() map[string]string {
	return map[string]string{"check_id": referenceCheck, "check_version": "1"}
}

func referenceDescriptor(id, protocolVersion string) adapter.Descriptor {
	category, _, _ := strings.Cut(id, ".")
	descriptor := adapter.Descriptor{
		AdapterID: id, Category: adapter.Category(category), DisplayName: "Scripted " + category,
		ImplementationVersion: "test-1", ProtocolVersions: []string{protocolVersion},
		ContractVersions: []string{"1"}, RequiredPermissions: []string{},
	}
	prefix := "urn:gameserver-controller:" + protocolVersion + ":"
	for _, row := range referenceCapabilities[id] {
		capability := adapter.Capability{
			Name: row.name, Version: row.version, Mutating: row.mutating, RequiredPermissions: []string{},
			InputSchemaURI: prefix + row.schema + "-input", OutputSchemaURI: prefix + row.schema + "-output",
		}
		if row.output != "" {
			capability.OutputSchemaURI = prefix + row.output
		}
		if row.name == "game.readiness.check" {
			capability.Constraints = referenceDocument{"readiness_check_sets": []referenceDocument{{
				"game_release_id": referenceRelease, "environment_ids": []string{referenceEnvironment},
				"readiness_check_set_id": referenceReadinessSet, "required_checks": []map[string]string{referenceCheckSet()},
			}}}
		}
		applyReferenceBackupConstraints(&descriptor, &capability)
		descriptor.Capabilities = append(descriptor.Capabilities, capability)
	}
	return descriptor
}

// TestHelperReferenceAdapter serves the existing scripted test adapter over
// the production process transport. The fixture files model state shared by
// separate provider processes and survive a controller process ending.
func TestHelperReferenceAdapter(t *testing.T) {
	id := os.Getenv(referenceAdapterEnv)
	if id == "" {
		return
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	provider := &referenceProvider{
		Scripted:    fakeadapter.New(referenceDescriptor(id, schemas.ProtocolVersion())),
		directory:   os.Getenv(referenceDirectoryEnv),
		pauseCreate: os.Getenv(referencePauseEnv) == "1",
	}
	if err := provider.loadFixtureWorld(); err != nil {
		t.Fatal(err)
	}
	if err := serveReferenceProvider(provider, schemas); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

func serveReferenceProvider(provider *referenceProvider, schemas *schemaregistry.Registry) error {
	options := adapterprocess.ServeOptions{Schemas: schemas, EnableLocalStreams: true}
	if !provider.pauseCreate {
		return adapterprocess.Serve(context.Background(), provider, os.Stdin, os.Stdout, options)
	}

	// Serve handles one RPC at a time. Watch the transport separately so
	// the fake cannot remain blocked in Invoke after its controller dies.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, writer := io.Pipe()
	defer reader.Close()
	go func() {
		_, err := io.Copy(writer, os.Stdin)
		cancel()
		// PipeWriter.CloseWithError always returns nil.
		_ = writer.CloseWithError(err)
	}()
	output := referencePausedOutput{ctx: ctx, output: os.Stdout, directory: provider.directory}
	if err := adapterprocess.Serve(ctx, provider, reader, output, options); err != nil {
		if ctx.Err() == nil && !referenceFileExists(provider.directory, referenceReleaseFile) {
			return err
		}
	}
	return referenceWriteJSON(filepath.Join(provider.directory, referenceProviderExit), "hosting stopped")
}

type referenceProvider struct {
	*fakeadapter.Scripted
	directory   string
	pauseCreate bool
	world       string
}

type referenceCall struct {
	Capability string          `json:"capability"`
	Input      json.RawMessage `json:"input"`
}

func (p *referenceProvider) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	var input referenceDocument
	if err := json.Unmarshal(request.Params.Input, &input); err != nil {
		return adapter.InvokeResponse{}, err
	}
	capability := request.Params.Capability
	if err := p.admit(referenceCall{Capability: capability, Input: request.Params.Input}); err != nil {
		return adapter.InvokeResponse{}, err
	}
	now := time.Now().UTC()
	result, err := p.observeRequest(ctx, request, input, now.Format(time.RFC3339Nano))
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, io.ErrClosedPipe) {
			fmt.Fprintln(os.Stderr, err)
		}
		return adapter.InvokeResponse{}, err
	}
	if err := p.holdReplyIfRequested(ctx, capability); err != nil {
		return adapter.InvokeResponse{}, err
	}
	if err := p.delayReplyIfRequested(ctx, capability); err != nil {
		return adapter.InvokeResponse{}, err
	}
	output, err := json.Marshal(result)
	if err != nil {
		return adapter.InvokeResponse{}, err
	}
	reply := fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: output, ObservedAt: now}
	if err := p.SetScript(capability, reply); err != nil {
		return adapter.InvokeResponse{}, err
	}
	return p.Scripted.Invoke(ctx, request)
}

// holdReplyIfRequested withholds the reply for the capability named in the
// hold file once its effect is applied, as if the reply were lost. It
// records that the effect was applied and waits until the test releases
// the call or the call ends.
func (p *referenceProvider) holdReplyIfRequested(ctx context.Context, capability string) error {
	if !referenceFileExists(p.directory, referenceHoldReply) {
		return nil
	}
	var held string
	if err := referenceReadJSON(filepath.Join(p.directory, referenceHoldReply), &held); err != nil {
		return err
	}
	if held != capability {
		return nil
	}
	if err := referenceWriteJSON(filepath.Join(p.directory, referenceHeldApplied), capability); err != nil {
		return err
	}
	if _, err := pollReferenceMarker(ctx, filepath.Join(p.directory, referenceHeldReleased)); err != nil {
		return err
	}
	return errors.New("the held reply was released without an answer")
}

func (p *referenceProvider) log(call referenceCall) error {
	return appendReferenceJSONLine(p.callLog(), call)
}

// callLog is the record of the calls that reached this adapter.
func (p *referenceProvider) callLog() string {
	return filepath.Join(p.directory, string(p.Descriptor().Category)+".jsonl")
}

// appendReferenceJSONLine appends value to path as one JSON line.
func appendReferenceJSONLine(path string, value any) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(json.NewEncoder(file).Encode(value), file.Close())
}

func (p *referenceProvider) observe(ctx context.Context, capability string, input referenceDocument, now string) (referenceDocument, error) {
	switch p.Descriptor().Category {
	case adapter.CategoryHosting:
		return p.hosting(ctx, capability, input, now)
	case adapter.CategoryExecution:
		return p.execution(capability, input, now)
	case adapter.CategoryGame:
		return p.game(capability, input, now)
	default:
		return nil, fmt.Errorf("unexpected fixture capability %q", capability)
	}
}

func referenceInstance() referenceDocument {
	return referenceDocument{"adapter_id": referenceHosting, "environment_id": referenceEnvironment, "resource_kind": "instance", "external_id": referenceVM}
}

func referenceArtifactChecksum() referenceDocument {
	return referenceDocument{"algorithm": "sha256", "digest": strings.Repeat("b", 64)}
}

func referenceBootstrap() referenceDocument {
	return referenceDocument{"source_uri": "https://example.invalid/bootstrap.sh", "revision": "reference-1",
		"digest": "sha256:" + strings.Repeat("a", 64), "inputs": referenceDocument{}}
}

func referenceOS() referenceDocument {
	return referenceDocument{"provider_os_id": "debian-13", "distribution": "debian", "version": "13", "architecture": "x86_64"}
}

func (p *referenceProvider) hosting(ctx context.Context, capability string, input referenceDocument, now string) (referenceDocument, error) {
	instance := p.instance()
	switch capability {
	case "hosting.instance.create":
		return p.createVM(ctx, input, now)
	case "hosting.instance.find_by_resource_key":
		return p.findVM(input, now)
	case "hosting.instance.wait":
		return referenceDocument{"instance_ref": instance, "operation_status": "succeeded", "instance_state": "active", "observed_at": now}, nil
	case "hosting.instance.inspect":
		return p.inspectVM(instance, now)
	case "hosting.instance.destroy":
		return p.destroyVM(instance, now)
	case "hosting.bootstrap.deliver", "hosting.bootstrap.inspect":
		return referenceBootstrapResult(instance, now), nil
	default:
		return nil, fmt.Errorf("unexpected hosting capability %q", capability)
	}
}

// instance is the VM the provider currently owns. A VM created after a
// destroy is a different resource with its own ID.
func (p *referenceProvider) instance() referenceDocument {
	instance := referenceInstance()
	if referenceFileExists(p.directory, referenceVMReplaced) {
		instance["external_id"] = referenceReplacement
	}
	return instance
}

// replaceDestroyedVM gives the next VM its own ID and an empty disk: no unit
// and no world data survive from the destroyed one.
func (p *referenceProvider) replaceDestroyedVM() error {
	if !referenceFileExists(p.directory, referenceVMDestroyed) {
		return nil
	}
	if err := referenceWriteJSON(filepath.Join(p.directory, referenceVMReplaced), referenceReplacement); err != nil {
		return err
	}
	for _, name := range []string{referenceVMDestroyed, filepath.Base(p.unitPath()), referenceRestoredWorldFile} {
		if err := os.Remove(filepath.Join(p.directory, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// requireRestoredReplacement refuses to start the game on a replacement VM
// that does not hold the exact backed-up world.
func (p *referenceProvider) requireRestoredReplacement() error {
	if !referenceFileExists(p.directory, referenceVMReplaced) {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(p.directory, referenceRestoredWorldFile))
	if err != nil || string(data) != p.fixtureWorld() {
		return errors.New("replacement VM started without the restored world")
	}
	return p.awaitPaperReadback()
}

// inspectVM reports the VM destroyed once the fixture destroyed it, or the
// state a test wrote to the referenceVMState file.
func (p *referenceProvider) inspectVM(instance referenceDocument, now string) (referenceDocument, error) {
	if referenceFileExists(p.directory, referenceVMDestroyed) {
		return referenceDocument{"instance_ref": instance, "state": "destroyed", "observed_at": now}, nil
	}
	if referenceFileExists(p.directory, referenceVMState) {
		var state string
		err := referenceReadJSON(filepath.Join(p.directory, referenceVMState), &state)
		return referenceDocument{"instance_ref": instance, "state": state, "observed_at": now}, err
	}
	return referenceDocument{"instance_ref": instance, "state": "active", "region_id": "region-test", "plan_id": "small", "os": referenceOS(), "observed_at": now}, nil
}

func (p *referenceProvider) destroyVM(instance referenceDocument, now string) (referenceDocument, error) {
	if err := referenceWriteJSON(filepath.Join(p.directory, referenceVMDestroyed), instance["external_id"]); err != nil {
		return nil, err
	}
	return referenceDocument{"instance_ref": instance, "outcome": "completed", "state": "destroyed", "observed_at": now}, nil
}

func referenceBootstrapResult(instance referenceDocument, now string) referenceDocument {
	execution := referenceDocument{"adapter_id": referenceHosting, "environment_id": referenceEnvironment, "resource_kind": "bootstrap-execution", "external_id": "bootstrap-reference-1"}
	bootstrap := referenceBootstrap()
	return referenceDocument{"instance_ref": instance, "bootstrap_execution_ref": execution,
		"revision": bootstrap["revision"], "digest": bootstrap["digest"], "state": "succeeded", "observed_at": now,
		"started_at": now, "completed_at": now, "exit_code": 0,
		"validation_evidence": []referenceDocument{{"check_id": "bootstrap-complete", "result": "pass", "observed_at": now}}}
}

func (p *referenceProvider) createVM(ctx context.Context, input referenceDocument, now string) (referenceDocument, error) {
	key, ok := input["resource_key"].(string)
	if !ok || key == "" {
		return nil, errors.New("VM create requires the controller's resource key")
	}
	if err := p.replaceDestroyedVM(); err != nil {
		return nil, err
	}
	if err := referenceWriteJSON(filepath.Join(p.directory, referenceVMLedger), key); err != nil {
		return nil, err
	}
	if p.pauseCreate {
		if err := p.awaitRelease(ctx); err != nil {
			return nil, err
		}
	}
	return referenceDocument{"instance_ref": p.instance(), "state": "creating", "observed_at": now}, nil
}

func (p *referenceProvider) findVM(input referenceDocument, now string) (referenceDocument, error) {
	var key string
	if err := referenceReadJSON(filepath.Join(p.directory, referenceVMLedger), &key); err != nil {
		return nil, err
	}
	matches := []referenceDocument{}
	if key == input["resource_key"] {
		matches = append(matches, referenceDocument{"instance_ref": p.instance(), "state": "active"})
	}
	return referenceDocument{"resource_key": input["resource_key"], "inventory_complete": true, "matches": matches, "observed_at": now}, nil
}

func (p *referenceProvider) awaitRelease(ctx context.Context) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !referenceFileExists(p.directory, referenceReleaseFile) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return io.ErrClosedPipe
}

type referenceUnitState struct {
	State  string
	Starts int
}

func (s referenceUnitState) runtimeID() string { return fmt.Sprintf("unit-incarnation-%d", s.Starts) }

func (p *referenceProvider) unitPath() string {
	return filepath.Join(p.directory, "provider-unit.json")
}

func (p *referenceProvider) execution(capability string, input referenceDocument, now string) (referenceDocument, error) {
	if capability == "execution.unit.create" {
		return p.createUnit(input, now)
	}
	var unit referenceUnitState
	if err := referenceReadJSON(p.unitPath(), &unit); err != nil {
		return nil, err
	}
	result := referenceDocument{"unit_ref": input["unit_ref"], "observed_at": now}
	switch capability {
	case "execution.unit.inspect":
		result["state"] = unit.State
		result["runtime_id"] = unit.runtimeID()
		result["release_ref"], result["target"] = referenceRelease, p.gameTarget()
		return result, nil
	case "execution.unit.start":
		if err := p.requireRestoredReplacement(); err != nil {
			return nil, err
		}
		return p.changeUnit(unit, result, "stopped", "running")
	case "execution.unit.graceful_stop":
		return p.changeUnit(unit, result, "running", "stopped")
	case "execution.unit.restart":
		return p.restartUnit(unit, input, result)
	default:
		return nil, fmt.Errorf("unexpected execution capability %q", capability)
	}
}

func (p *referenceProvider) createUnit(input referenceDocument, now string) (referenceDocument, error) {
	if input["start"] != false {
		return nil, errors.New("unit creation must not start the unit")
	}
	if err := referenceWriteJSON(p.unitPath(), referenceUnitState{State: "stopped"}); err != nil {
		return nil, err
	}
	return referenceDocument{"unit_ref": input["unit_ref"], "target": input["target"], "release_id": referenceRelease,
		"definition_checksum": referenceArtifactChecksum(), "outcome": "created", "state": "stopped",
		"started_by_request": false, "persistent_data_preserved": true, "observed_at": now}, nil
}

func (p *referenceProvider) changeUnit(unit referenceUnitState, result referenceDocument, from, to string) (referenceDocument, error) {
	if unit.State != from {
		return nil, fmt.Errorf("cannot transition scripted unit from %q to %q, current state %q", from, to, unit.State)
	}
	unit.State = to
	if to == "running" {
		unit.Starts++
	}
	if err := referenceWriteJSON(p.unitPath(), unit); err != nil {
		return nil, err
	}
	result["state"] = unit.State
	result["outcome"] = "completed"
	return result, nil
}

func (p *referenceProvider) game(capability string, input referenceDocument, now string) (referenceDocument, error) {
	switch capability {
	case "game.install":
		return p.installReply(input, now)
	case "game.readiness.check":
		return p.gameReadiness(now)
	case "game.health.check":
		return p.gameHealth(input, now)
	case "game.save.request":
		return referenceDocument{"target": input["target"], "release_id": referenceRelease, "outcome": "confirmed", "observed_at": now, "saved_at": now}, nil
	default:
		return nil, fmt.Errorf("unexpected game capability %q", capability)
	}
}

func (p *referenceProvider) installReply(input referenceDocument, now string) (referenceDocument, error) {
	checksum := referenceArtifactChecksum()
	reply := referenceDocument{"target": input["target"], "release_id": referenceRelease, "outcome": "installed",
		"artifact_verification": "verified", "installation_started": true, "observed_at": now,
		"artifact_results": []referenceDocument{{
			"artifact_id": "server-jar", "result": "verified", "expected_checksum": checksum, "observed_checksum": checksum,
		}}}
	var override referenceDocument
	err := referenceReadJSON(filepath.Join(p.directory, referenceInstallReplyFile), &override)
	if errors.Is(err, os.ErrNotExist) {
		return reply, nil
	}
	if err != nil {
		return nil, err
	}
	maps.Copy(reply, override)
	return reply, nil
}

func (p *referenceProvider) gameReadiness(now string) (referenceDocument, error) {
	var unit referenceUnitState
	if err := referenceReadJSON(p.unitPath(), &unit); err != nil {
		return nil, err
	}
	if unit.State != "running" {
		return nil, errors.New("a stopped fixture runtime cannot be ready")
	}
	return referenceDocument{"server_id": referenceServer, "environment_id": referenceEnvironment, "instance_ref": p.instance(),
		"game_release_id": referenceRelease, "observed_at": now, "runtime_id": unit.runtimeID(),
		"check_results": []referenceDocument{{"check_id": referenceCheck, "check_version": "1", "result": "pass", "observed_at": now}}}, nil
}

func referenceFileExists(directory, filename string) bool {
	_, err := os.Stat(filepath.Join(directory, filename))
	return err == nil
}

func referenceReadJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func referenceWriteJSON(path string, value any) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	if err := errors.Join(json.NewEncoder(temporary).Encode(value), temporary.Close()); err != nil {
		return errors.Join(err, os.Remove(temporary.Name()))
	}
	// Readers only consult the final path. Publish the closed file so
	// they never decode JSON from the middle of a write.
	if err := os.Rename(temporary.Name(), path); err != nil {
		return errors.Join(err, os.Remove(temporary.Name()))
	}
	return nil
}

// TestReferenceProviderTransportRetainsVM exercises the fixture process and
// protocol schema checks independently from Runtime.Build. That makes it
// runnable on Windows, where Build's process preflight uses Unix mode bits.
func TestReferenceProviderTransportRetainsVM(t *testing.T) {
	fixture := newFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	registry, closeFirst := startReferenceProviderTransport(t, ctx, fixture)
	resourceKey := "gsc-" + strings.Repeat("a", 64)
	create := referenceDocument{"server_id": referenceServer, "environment_id": referenceEnvironment, "resource_key": resourceKey,
		"region_id": "region-test", "plan_id": "small", "os": referenceOS()}
	created := invokeReferenceHosting(t, ctx, registry, "hosting.instance.create", create)
	if !reflect.DeepEqual(created["instance_ref"], referenceInstance()) {
		t.Fatalf("provider create result = %v", created)
	}
	closeFirst()

	registry, _ = startReferenceProviderTransport(t, ctx, fixture)
	found := invokeReferenceHosting(t, ctx, registry, "hosting.instance.find_by_resource_key", referenceDocument{"resource_key": resourceKey})
	want := []any{referenceDocument{"instance_ref": referenceInstance(), "state": "active"}}
	if found["resource_key"] != resourceKey || found["inventory_complete"] != true || !reflect.DeepEqual(found["matches"], want) {
		t.Fatalf("restarted fixture did not report the exact retained VM: %v", found)
	}
	unrelated := "gsc-" + strings.Repeat("b", 64)
	miss := invokeReferenceHosting(t, ctx, registry, "hosting.instance.find_by_resource_key", referenceDocument{"resource_key": unrelated})
	if !reflect.DeepEqual(miss["matches"], []any{}) {
		t.Fatalf("lookup of another key unexpectedly found the retained VM: %v", miss)
	}
}

func startReferenceProviderTransport(t *testing.T, ctx context.Context, fixture fixture) (*adapter.Registry, func()) {
	t.Helper()
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	process, err := adapterprocess.Start(ctx, schemas, adapterprocess.Config{
		Path: fixture.executable, Args: []string{"-test.run=^TestHelperReferenceAdapter$"},
		Env:          []string{referenceAdapterEnv + "=" + referenceHosting, referenceDirectoryEnv + "=" + fixture.dir, referenceChildRace},
		ControllerID: "test.controller", ControllerVersion: "test-build",
	})
	if err != nil {
		t.Fatal(err)
	}
	closeProcess := func() {
		if err := process.Close(); err != nil {
			t.Error(err)
		}
	}
	closeOnce := sync.OnceFunc(closeProcess)
	t.Cleanup(closeOnce)
	registry, err := adapter.NewRegistry(schemas)
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(process); err != nil {
		t.Fatal(err)
	}
	return registry, closeOnce
}

func invokeReferenceHosting(t *testing.T, ctx context.Context, registry *adapter.Registry, capability string, input referenceDocument) referenceDocument {
	t.Helper()
	request := adapter.InvokeRequest{JSONRPC: "2.0", ID: "request-1", Method: "adapter.invoke",
		Params: adapter.InvokeParams{ProtocolVersion: registry.ProtocolVersion(), Capability: capability, Input: referenceJSON(t, input),
			RequestContext: adapter.RequestContext{RequestID: "request-1", CorrelationID: "correlation-1",
				OperationID: "operation-1", StepID: "step-1", IdempotencyKey: "request-key",
				ServerID: referenceServer, EnvironmentID: referenceEnvironment, Deadline: time.Now().Add(5 * time.Second)}}}
	reply, err := registry.Invoke(ctx, referenceHosting, request)
	if err != nil || reply.Result.Outcome != adapter.OutcomeCompleted {
		t.Fatalf("invoke %s: %v, %s", capability, err, reply.Result.Outcome)
	}
	var output referenceDocument
	if err := json.Unmarshal(reply.Result.Output, &output); err != nil {
		t.Fatal(err)
	}
	return output
}
