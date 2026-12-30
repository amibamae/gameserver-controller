package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	backupEngineWorld      = "synthetic world data"
	backupEngineGeneration = "backup-engine-generation"
	backupEngineID         = "backup-engine-evidence"
	backupEngineVersionID  = "stored-v7"

	// backupEngineLimit only stops a test that hangs. It is far more than a test
	// needs, because a slow runner has needed over 20 seconds.
	backupEngineLimit = 2 * time.Minute
)

// TestServerBackupEnginePersistsVerifiedOfflineEvidence drives a real backup
// plan through bbolt and the file-backed brokers, with adapters at the stream
// boundary. The corrupt case deliberately reports the same good metadata.
func TestServerBackupEnginePersistsVerifiedOfflineEvidence(t *testing.T) {
	for _, test := range []struct {
		name    string
		corrupt bool
	}{
		{name: "exact readback"},
		{name: "same-size corrupt readback", corrupt: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), backupEngineLimit)
			defer cancel()
			f := newBackupEngineEvidence(t, ctx, test.corrupt)
			completed, err := f.engine.Run(ctx, backupEngineID)
			if err != nil {
				t.Fatal(err)
			}
			current, err := f.durable.GetOperation(backupEngineID)
			if err != nil || !reflect.DeepEqual(current.Record, completed.Record) {
				t.Fatalf("runner result was not persisted: get error %v", err)
			}
			if test.corrupt {
				assertBackupEngineCorrupt(t, current.Record)
			} else {
				assertBackupEngineVerified(t, current.Record)
			}
			f.assertBackupCalls(t)
			f.assertStoppedGeneration(t)
		})
	}
}

type backupEngineEvidence struct {
	durable    *store.BoltStore
	definition *ServerBackupWorkflow
	engine     *Engine
	backupID   string
	runtime    *backupEngineRuntime // nil: the runtime stays stopped
	corrupt    bool
	calls      []string
	uploaded   []byte
}

func newBackupEngineEvidence(t *testing.T, ctx context.Context, corrupt bool) *backupEngineEvidence {
	t.Helper()
	template, operation := newBackupPlanFixture(t, false)
	f := &backupEngineEvidence{durable: openBackupEngineStore(t, filepath.Join(t.TempDir(), "controller.db"), operation.ProtocolVersion), backupID: backupEngineID, corrupt: corrupt}
	f.openBackupEngine(t, template)
	f.acceptBackup(t, ctx, operation, 82)
	return f
}

// openBackupEngine builds the backup workflow and its engine over the
// fixture's store, scripted adapters and file-backed broker.
func (f *backupEngineEvidence) openBackupEngine(t *testing.T, template *ServerBackupWorkflow) {
	t.Helper()
	registry := f.registerBackupScripts(t, template)
	profile := template.profiles.(staticServerBackupProfileResolver).profile
	profile.StorageProfileID = "test-storage"
	profile.UnitRef = json.RawMessage(startTestUnit)
	profile.WorldFormat = "paper-world"
	// Reuse the package's file-broker fixture, which invokes the actual
	// constructor on POSIX and accounts for Windows FileMode semantics.
	broker := brokerR3New(t, 4096)
	var err error
	f.definition, err = NewServerBackupWorkflow(f.durable, registry, template.schemas,
		staticServerBackupProfileResolver{profile: profile}, broker, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	definitions := NewDefinitions()
	if err := definitions.Register("server.backup", f.definition); err != nil {
		t.Fatal(err)
	}
	f.engine, err = NewEngine(f.durable, registry, template.schemas, definitions, &testResumeAuthorizer{}, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
}

func openBackupEngineStore(t *testing.T, path, version string) *store.BoltStore {
	t.Helper()
	durable, err := store.OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := durable.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := seedStoppedStartTestServer(durable, version); err != nil {
		t.Fatal(err)
	}
	seedKnownGeneration(t, durable, version, backupEngineGeneration)
	return durable
}

func (f *backupEngineEvidence) acceptBackup(t *testing.T, ctx context.Context, operation store.OperationRecord, proof byte) {
	t.Helper()
	operation.OperationID = f.backupID
	operation.ActorID = "backup-operator"
	operation.IdempotencyKey = f.backupID + "-key"
	operation.RequestFingerprint = "sha256:" + strings.Repeat("b", 64)
	operation.CreatedAt = time.Now().UTC()
	operation.Target = store.OperationTarget{ServerID: startTestServerID, EnvironmentID: startTestEnvID, InstanceRef: json.RawMessage(startTestInstance)}
	var err error
	operation.Steps, err = f.definition.BuildPlan(ctx, operation)
	if err != nil {
		t.Fatal(err)
	}
	scope := store.LogicalServerLockScope(startTestEnvID, startTestServerID)
	if _, replayed, err := f.durable.AcceptOperation(operation, testProof(proof), []string{scope}); err != nil || replayed {
		t.Fatalf("accept backup: replayed %v, error %v", replayed, err)
	}
}

func (f *backupEngineEvidence) registerBackupScripts(t *testing.T, template *ServerBackupWorkflow) *adapter.Registry {
	t.Helper()
	registry, err := adapter.NewRegistry(workflowTestSchemas(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, descriptor := range template.adapters.(backupDescriptorRuntime).descriptors {
		makeBackupScriptStreamAware(&descriptor)
		script := &backupEngineScript{Scripted: fakeadapter.New(descriptor), evidence: f}
		if err := registry.Register(script); err != nil {
			t.Fatal(err)
		}
	}
	return registry
}

var backupEngineStreamDirections = map[string]string{
	"game.backup.capture":  "adapter_to_controller",
	"storage.object.put":   "controller_to_adapter",
	"storage.object.get":   "adapter_to_controller",
	"game.backup.validate": "controller_to_adapter",
}

func makeBackupScriptStreamAware(descriptor *adapter.Descriptor) {
	if descriptor.Category == adapter.CategoryGame {
		descriptor.AdapterID = "game.paper"
	}
	for i := range descriptor.Capabilities {
		capability := &descriptor.Capabilities[i]
		if direction := backupEngineStreamDirections[capability.Name]; direction != "" {
			capability.Constraints = map[string]any{"stream_transfer_direction": direction}
			descriptor.StreamTransportProfiles = []string{"local-unix-stream-v1"}
		}
	}
}

type backupEngineScript struct {
	*fakeadapter.Scripted
	evidence *backupEngineEvidence
}

func (s *backupEngineScript) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	name := request.Params.Capability
	s.evidence.calls = append(s.evidence.calls, name)
	now := time.Now().UTC()
	output, err := s.evidence.backupReply(request, now.Format(time.RFC3339Nano))
	if err != nil {
		return adapter.InvokeResponse{}, fmt.Errorf("%s: %w", name, err)
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return adapter.InvokeResponse{}, err
	}
	if err := s.SetScript(name, fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: raw, ObservedAt: now}); err != nil {
		return adapter.InvokeResponse{}, err
	}
	return s.Scripted.Invoke(ctx, request)
}

func (f *backupEngineEvidence) backupReply(request adapter.InvokeRequest, now string) (map[string]any, error) {
	input := decodeObject(request.Params.Input)
	if output, live := f.runtime.reply(request.Params.Capability, input, now); live {
		return output, nil
	}
	switch request.Params.Capability {
	case "hosting.instance.inspect":
		return map[string]any{"instance_ref": input["instance_ref"], "state": "active", "observed_at": now}, nil
	case "execution.unit.inspect":
		return map[string]any{"unit_ref": input["unit_ref"], "state": "stopped", "observed_at": now}, nil
	case "game.data.describe":
		return backupEngineDataDescription(input, now), nil
	case "game.backup.prepare":
		input["outcome"], input["preparation_id"], input["observed_at"] = "prepared", "offline-preparation", now
		input["consistency_evidence"] = "fixture runtime stopped"
		return input, nil
	case "game.backup.capture":
		return f.capture(request.Params.RequestContext, input, now)
	case "storage.object.put":
		return f.upload(request.Params.RequestContext, input, now)
	case "storage.object.get":
		return f.readback(request.Params.RequestContext, input, now)
	case "game.backup.validate":
		return f.validate(request.Params.RequestContext, input, now)
	default:
		return nil, fmt.Errorf("unexpected capability %q", request.Params.Capability)
	}
}

func backupEngineDataDescription(input map[string]any, now string) map[string]any {
	return map[string]any{"target": input["target"], "release_id": input["release_id"], "observed_at": now,
		"data_sets": []any{map[string]any{"data_set_id": "world", "relative_paths": []string{"world"}, "required": true,
			"supported_consistency_modes": []string{"offline"}}}}
}

func (f *backupEngineEvidence) capture(ctx adapter.RequestContext, input map[string]any, now string) (map[string]any, error) {
	sink, err := backupEngineSink(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(sink, backupEngineWorld); err != nil {
		return nil, errors.Join(err, sink.Close())
	}
	if err := sink.Close(); err != nil {
		return nil, err
	}
	input["outcome"], input["stream_completed"], input["observed_at"] = "captured", true, now
	input["size_bytes"], input["checksum"] = len(backupEngineWorld), backupEngineChecksum()
	return input, nil
}

func (f *backupEngineEvidence) upload(ctx adapter.RequestContext, input map[string]any, now string) (map[string]any, error) {
	bytesFromCapture, err := backupEngineReadSource(ctx)
	if err != nil {
		return nil, err
	}
	if string(bytesFromCapture) != backupEngineWorld {
		return nil, errors.New("uploaded bytes differ from the captured world")
	}
	f.uploaded = bytesFromCapture
	target := asStringMap(input["target"])
	object := maps.Clone(target)
	object["version_id"] = backupEngineVersionID
	return map[string]any{"target": target, "object_ref": object, "upload_state": "uploaded", "bytes_received": len(bytesFromCapture), "observed_at": now}, nil
}

func (f *backupEngineEvidence) readback(ctx adapter.RequestContext, input map[string]any, now string) (map[string]any, error) {
	if err := f.checkBackupNotYetVerified(); err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(input["object_ref"], backupEngineObject(f.backupID)) {
		return nil, fmt.Errorf("readback did not request the exact uploaded object: %v", input["object_ref"])
	}
	sink, err := backupEngineSink(ctx)
	if err != nil {
		return nil, err
	}
	data := slices.Clone(f.uploaded)
	if f.corrupt {
		data[0] ^= 1
	}
	// The controller closes and verifies the stream after the adapter
	// responds. The corrupt adapter claims the original checksum anyway.
	if _, err := sink.Write(data); err != nil {
		return nil, err
	}
	return map[string]any{"object_ref": input["object_ref"], "transfer_state": "complete", "bytes_sent": len(data),
		"computed_checksum": backupEngineChecksum(), "observed_at": now}, nil
}

func (f *backupEngineEvidence) checkBackupNotYetVerified() error {
	current, err := f.durable.GetOperation(f.backupID)
	if err != nil {
		return err
	}
	put := operationStep(current.Record, backupDataStepID("upload", "world"))
	if current.Record.Status != protocolstate.OperationRunning || put.Status != protocolstate.StepSucceeded || len(current.Record.Result) != 0 {
		return errors.New("upload was not durably recorded, or backup was already reported verified before readback")
	}
	return nil
}

func (f *backupEngineEvidence) validate(ctx adapter.RequestContext, input map[string]any, now string) (map[string]any, error) {
	validated, err := backupEngineReadSource(ctx)
	if err != nil {
		return nil, err
	}
	if string(validated) != backupEngineWorld {
		return nil, errors.New("game validation did not receive exact readback bytes")
	}
	manifest := asStringMap(input["manifest"])
	return map[string]any{"backup_id": input["backup_id"], "environment_id": input["environment_id"],
		"data_generation_id": manifest["data_generation_id"], "validation_result": "valid", "observed_at": now,
		"check_results": []any{map[string]any{"check_id": "paper.backup.archive", "check_version": "1", "result": "pass", "observed_at": now}}}, nil
}

func backupEngineSink(ctx adapter.RequestContext) (io.WriteCloser, error) {
	if len(ctx.StreamTransfers) != 1 {
		return nil, fmt.Errorf("expected exactly one destination, got %d", len(ctx.StreamTransfers))
	}
	return ctx.CreateStream(ctx.StreamTransfers[0].TransferID)
}

func backupEngineReadSource(ctx adapter.RequestContext) ([]byte, error) {
	if len(ctx.StreamTransfers) != 1 {
		return nil, fmt.Errorf("expected exactly one source, got %d", len(ctx.StreamTransfers))
	}
	source, err := ctx.OpenStream(ctx.StreamTransfers[0].TransferID)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(source)
	return data, errors.Join(err, source.Close())
}

func backupEngineChecksum() map[string]any {
	digest := sha256.Sum256([]byte(backupEngineWorld))
	return map[string]any{"algorithm": "sha256", "digest": hex.EncodeToString(digest[:])}
}

func backupEngineObject(backupID string) map[string]any {
	return map[string]any{
		"adapter_id": "storage.fake", "storage_profile_id": "test-storage", "environment_id": startTestEnvID,
		"container": "backups", "key": startTestServerID + "/" + backupID + "/world", "version_id": backupEngineVersionID,
	}
}

func (f *backupEngineEvidence) assertBackupCalls(t *testing.T) {
	t.Helper()
	want := []string{"hosting.instance.inspect", "execution.unit.inspect", "game.data.describe", "game.backup.prepare",
		"game.backup.capture", "storage.object.put", "storage.object.get"}
	if !f.corrupt {
		want = append(want, "game.backup.validate", "execution.unit.inspect")
	}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("adapter call order = %v, want %v", f.calls, want)
	}
}

func (f *backupEngineEvidence) assertStoppedGeneration(t *testing.T) {
	t.Helper()
	current, err := f.durable.GetLogicalServer(startTestEnvID, startTestServerID)
	if err != nil {
		t.Fatal(err)
	}
	server := current.Record
	if server.LifecycleState != protocolstate.ServerStopped || server.DataGenerationID != backupEngineGeneration || server.DataGenerationStatus != "known" {
		t.Fatalf("backup changed the stopped generation: state %q, generation %q, status %q",
			server.LifecycleState, server.DataGenerationID, server.DataGenerationStatus)
	}
}

func assertBackupEngineVerified(t *testing.T, operation store.OperationRecord) {
	t.Helper()
	if operation.Status != protocolstate.OperationSucceeded || operation.BackupInitialLifecycleState != protocolstate.ServerStopped {
		t.Fatalf("backup ended %q from %q: %s", operation.Status, operation.BackupInitialLifecycleState, operation.Error)
	}
	result := decodeObject(operation.Result)
	data := asStringMap(result["operation_data"])
	if data["backup_id"] != backupEngineID || data["data_generation_id"] != backupEngineGeneration || data["final_lifecycle_state"] != "stopped" {
		t.Fatalf("backup result missing the exact generation and stopped state: %s", operation.Result)
	}
	manifest := asStringMap(data["manifest"])
	assertBackupEngineManifest(t, manifest)
}

func assertBackupEngineManifest(t *testing.T, manifest map[string]any) {
	t.Helper()
	if manifest["data_generation_id"] != backupEngineGeneration || manifest["server_id"] != startTestServerID ||
		manifest["environment_id"] != startTestEnvID || asStringMap(manifest["consistency"])["mode"] != "offline" {
		t.Fatalf("offline manifest not bound to the server generation: %v", manifest)
	}
	objects := asAnySlice(manifest["objects"])
	if len(objects) != 1 {
		t.Fatalf("manifest records %d objects, want 1", len(objects))
	}
	assertBackupEngineManifestObject(t, asStringMap(objects[0]))
}

func assertBackupEngineManifestObject(t *testing.T, object map[string]any) {
	t.Helper()
	if !reflect.DeepEqual(object["object_ref"], backupEngineObject(backupEngineID)) || object["checksum"] != backupEngineChecksum()["digest"] {
		t.Fatalf("manifest object is not bound to the exact stored version and SHA-256: %v", object)
	}
	size, err := integerFromAny(object["size_bytes"])
	if err != nil || size != int64(len(backupEngineWorld)) {
		t.Fatalf("manifest size = %d, %v", size, err)
	}
}

func assertBackupEngineCorrupt(t *testing.T, operation store.OperationRecord) {
	t.Helper()
	code := stringValueMap(decodeObject(operation.Error), "code")
	step := operationStep(operation, backupDataStepID("readback", "world"))
	if operation.Status != protocolstate.OperationFailed || code != "core.adapter.invocation_failed" || step.Status != protocolstate.StepFailed {
		t.Fatalf("corrupt readback ended %q with step %q: %s", operation.Status, step.Status, operation.Error)
	}
	if _, verified := decodeObject(operation.Result)["operation_data"]; verified {
		t.Fatalf("corrupt readback produced verified operation data: %s", operation.Result)
	}
}
