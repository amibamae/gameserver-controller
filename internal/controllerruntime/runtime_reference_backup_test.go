package controllerruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const referenceBackupProfileID = "offline-v1"

const referenceBackupYAML = `        backup:
          profile_id: offline-v1
          storage_container: reference-backups
          world_format: paper-world
          data_sets:
            - {data_set_id: world, relative_paths: [world], required: true, maximum_bytes: 64}
          validation_checks:
            - {check_id: paper.level-dat, check_version: "1"}
`

// TestReferenceControllerBacksUpThroughLocalStreams runs server.backup
// through a normally built controller: trusted configuration, the bbolt
// store, the runner, and scripted game and storage processes that exchange
// real bytes over the production local stream transport.
func TestReferenceControllerBacksUpThroughLocalStreams(t *testing.T) {
	requireReferenceLocalStreams(t)
	t.Run("exact readback", func(t *testing.T) {
		f, text, controller, ctx := openReferenceBackupController(t)
		provisioned := provisionReferenceBackupServer(t, ctx, controller)
		assertReferenceBackupProfileRefused(t, ctx, controller, f.dir)
		backup := runReferenceBackup(t, ctx, controller)
		server := assertReferenceBackupResult(t, controller, backup)
		if want := resumedBackupGeneration(backup.OperationID, provisioned.DataGenerationID); server.DataGenerationID != want {
			t.Fatalf("resumed server generation = %q, want %q after %q", server.DataGenerationID, want, provisioned.DataGenerationID)
		}
		assertReferenceBackupManifest(t, f.dir, backup, provisioned.DataGenerationID)
		assertReferenceBackupCalls(t, f.dir, true)
		assertReferenceBackupReplayAfterRestart(t, f, text, controller, backup)
	})
	t.Run("same-size corrupt readback", func(t *testing.T) {
		f, _, controller, ctx := openReferenceBackupController(t)
		provisionReferenceBackupServer(t, ctx, controller)
		if err := os.WriteFile(filepath.Join(f.dir, referenceCorruptReadback), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		accepted, replayed, err := acceptReferenceOperation(t, ctx, controller, "server.backup", referenceBackupRequest())
		if err != nil || replayed {
			t.Fatalf("accept server.backup = replayed %v, %v", replayed, err)
		}
		failed := waitReferenceOperationState(t, ctx, controller, accepted.Record.OperationID, protocolstate.OperationFailed)
		assertReferenceBackupRefused(t, failed)
		assertReferenceBackupCalls(t, f.dir, false)
	})
}

func requireReferenceLocalStreams(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the local stream transport for process adapters requires Linux")
	}
}

func openReferenceBackupController(t *testing.T) (referenceFixture, string, *Runtime, context.Context) {
	t.Helper()
	f := prepareReferenceFixture(t)
	text := f.backupConfigText(t, privateReferenceStreamRoot(t))
	controller := f.openConfig(t, text)
	cleanupReferenceController(t, controller)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	controller.StartRunner(ctx, func(message string, fields map[string]any) { t.Logf("runner: %s %v", message, fields) })
	return f, text, controller, ctx
}

func provisionReferenceBackupServer(t *testing.T, ctx context.Context, controller *Runtime) store.LogicalServer {
	t.Helper()
	runReferenceOperation(t, ctx, controller, "server.define", referenceDefinition())
	provisioned := runReferenceOperation(t, ctx, controller, "server.provision", referenceProvisionRequest())
	return assertReferenceReady(t, controller, provisioned)
}

func referenceBackupRequest() referenceDocument {
	return referenceDocument{"backup_profile": referenceBackupProfileID}
}

// backupConfigText makes the storage adapter a scripted process, offers both
// streamed adapters a private socket root, and enables the backup profile.
func (f referenceFixture) backupConfigText(t *testing.T, root string) string {
	t.Helper()
	text := f.configText(t, false)
	streamRoot := referenceStreamRootYAML(root)
	storage := "  - {id: " + referenceStorage + ", category: storage}"
	text = replaceReferenceConfig(t, text, storage, f.processAdapterYAML(t, referenceStorage, "storage", false)+streamRoot)
	game := f.processAdapterYAML(t, referenceGame, "game", false)
	text = replaceReferenceConfig(t, text, game, game+streamRoot)
	staging := fmt.Sprintf("  backup_staging: {path: %s, max_staging_bytes: 4096, transfer_lifetime: 1m, artifact_lifetime: 10m}\n",
		strconv.Quote(filepath.Join(f.dir, "backup-staging")))
	text = replaceReferenceConfig(t, text, "  defaults: {", staging+"  defaults: {")
	return text + referenceBackupYAML
}

func replaceReferenceConfig(t *testing.T, text, old, replacement string) string {
	t.Helper()
	if strings.Count(text, old) != 1 {
		t.Fatalf("reference config does not contain exactly one %q", old)
	}
	return strings.Replace(text, old, replacement, 1)
}

// privateReferenceStreamRoot returns a short owner-only directory. The
// controller refuses a socket root that other users can read.
func privateReferenceStreamRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "gsc-backup-stream-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	return root
}

func assertReferenceBackupManifest(t *testing.T, directory string, backup store.OperationRecord, generation string) {
	t.Helper()
	data := referenceResultData(t, backup)
	manifest, _ := data["manifest"].(map[string]any)
	if data["backup_id"] != backup.OperationID || manifest["data_generation_id"] != generation {
		t.Fatalf("backup result is not bound to its operation and generation: %s", backup.Result)
	}
	objects, _ := manifest["objects"].([]any)
	if len(objects) != 1 {
		t.Fatalf("manifest records %d objects, want 1: %v", len(objects), manifest)
	}
	object, _ := objects[0].(map[string]any)
	var stored any
	if err := referenceReadJSON(filepath.Join(directory, referenceStoredRefFile), &stored); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(referenceBackupWorld))
	if !reflect.DeepEqual(object["object_ref"], stored) || object["checksum"] != hex.EncodeToString(digest[:]) {
		t.Fatalf("manifest object is not the stored version and SHA-256: %v", object)
	}
	if size, ok := object["size_bytes"].(float64); !ok || int(size) != len(referenceBackupWorld) {
		t.Fatalf("manifest size = %v, want %d", object["size_bytes"], len(referenceBackupWorld))
	}
}

// assertReferenceBackupCalls checks that the ready server was saved and
// stopped before capture and resumed after validation, and that the corrupt
// readback reached neither validation nor the resume.
func assertReferenceBackupCalls(t *testing.T, directory string, verified bool) {
	t.Helper()
	game := []string{"game.install", "game.readiness.check", "game.data.describe", "game.save.request",
		"game.backup.prepare", "game.backup.capture"}
	execution := []string{"execution.unit.create", "execution.unit.start", "execution.unit.inspect",
		"execution.unit.inspect", "execution.unit.graceful_stop"}
	if verified {
		game = append(game, "game.backup.validate", "game.readiness.check")
		execution = append(execution, "execution.unit.start", "execution.unit.inspect")
	}
	assertReferenceCalls(t, directory, "game", game)
	assertReferenceCalls(t, directory, "execution", execution)
	assertReferenceCalls(t, directory, "storage", []string{"storage.object.put", "storage.object.get"})
	assertReferenceCalls(t, directory, "hosting", []string{
		"hosting.instance.create", "hosting.instance.wait", "hosting.bootstrap.deliver", "hosting.bootstrap.inspect",
		"hosting.instance.inspect",
	})
}

func assertReferenceBackupRefused(t *testing.T, failed store.OperationRecord) {
	t.Helper()
	var result map[string]json.RawMessage
	if len(failed.Result) != 0 {
		if err := json.Unmarshal(failed.Result, &result); err != nil {
			t.Fatalf("decode failed backup result: %v", err)
		}
	}
	if _, verified := result["operation_data"]; verified {
		t.Fatalf("corrupt readback produced verified operation data: %s", failed.Result)
	}
	digest := sha256.Sum256([]byte(referenceBackupDataSet))
	readback := referenceStep(t, failed, "readback-"+hex.EncodeToString(digest[:]))
	if readback.Status != protocolstate.StepFailed {
		t.Fatalf("readback step ended %q, want failed: %s", readback.Status, readback.Error)
	}
}

// assertReferenceBackupReplayAfterRestart closes the controller, builds a new
// one over the same store, and replays the identical backup request. The
// replay must return the recorded outcome without calling any adapter.
func assertReferenceBackupReplayAfterRestart(t *testing.T, f referenceFixture, text string, first *Runtime, original store.OperationRecord) {
	t.Helper()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	before := referenceCallCounts(t, f.dir)
	restarted := f.openConfig(t, text)
	cleanupReferenceController(t, restarted)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	replay, replayed, err := acceptReferenceOperation(t, ctx, restarted, "server.backup", referenceBackupRequest())
	if err != nil || !replayed || replay.Record.OperationID != original.OperationID {
		t.Fatalf("restarted backup replay = id %q, replayed %v, error %v; want %q", replay.Record.OperationID, replayed, err, original.OperationID)
	}
	if replay.Record.Status != protocolstate.OperationSucceeded || !reflect.DeepEqual(replay.Record.Result, original.Result) {
		t.Fatalf("restarted replay returned a different outcome: %s %s", replay.Record.Status, replay.Record.Result)
	}
	if after := referenceCallCounts(t, f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("replay after restart called adapters: %v -> %v", before, after)
	}
}

func referenceCallCounts(t *testing.T, directory string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, category := range []string{"hosting", "execution", "game", "storage"} {
		counts[category] = len(referenceCalls(t, directory, category))
	}
	return counts
}

// assertReferenceBackupProfileRefused checks that a request for any other
// backup profile is refused before it reaches an adapter.
func assertReferenceBackupProfileRefused(t *testing.T, ctx context.Context, controller *Runtime, directory string) {
	t.Helper()
	before := referenceCallCounts(t, directory)
	_, _, err := acceptReferenceOperation(t, ctx, controller, "server.backup", referenceDocument{"backup_profile": "other-profile"})
	if err == nil || !strings.Contains(err.Error(), "requested backup profile is not this server's configured reference backup profile") {
		t.Fatalf("backup with another profile returned %v", err)
	}
	if after := referenceCallCounts(t, directory); !reflect.DeepEqual(after, before) {
		t.Fatalf("refused backup profile reached adapters: %v -> %v", before, after)
	}
}

// TestReferenceControllerRefusesBackupWithoutStreams shows that Build fails
// closed when backup is configured but the game adapter was offered no
// stream transport, so it hides its streamed backup capabilities.
func TestReferenceControllerRefusesBackupWithoutStreams(t *testing.T) {
	requireReferenceLocalStreams(t)
	f := prepareReferenceFixture(t)
	root := privateReferenceStreamRoot(t)
	game := f.processAdapterYAML(t, referenceGame, "game", false)
	text := replaceReferenceConfig(t, f.backupConfigText(t, root), game+referenceStreamRootYAML(root), game)
	_, err := f.build(t, f.load(t, text), f.credentials)
	want := `server reference-paper lifecycle.reference: reference adapter "game.paper" lacks compatible game.backup.capture`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Build error = %v, want %q", err, want)
	}
}

func referenceStreamRootYAML(root string) string {
	return "\n      stream_socket_root: " + strconv.Quote(root)
}

// runReferenceBackup runs an exact backup to success. On failure it logs why
// the backup definition refused completion, which the engine reports only as
// a generic postcondition failure.
func runReferenceBackup(t *testing.T, ctx context.Context, controller *Runtime) store.OperationRecord {
	t.Helper()
	accepted, replayed, err := acceptReferenceOperation(t, ctx, controller, "server.backup", referenceBackupRequest())
	if err != nil || replayed {
		t.Fatalf("accept server.backup = replayed %v, %v", replayed, err)
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		current, err := controller.Store.GetOperation(accepted.Record.OperationID)
		if err != nil {
			t.Fatal(err)
		}
		if protocolstate.IsTerminalOperation(current.Record.Status) || current.Record.Status == protocolstate.OperationNeedsOperator {
			logReferenceBackupCompletion(t, ctx, controller, current.Record)
			return waitReferenceOperation(t, ctx, controller, current.Record.OperationID)
		}
		select {
		case <-ctx.Done():
			return waitReferenceOperation(t, ctx, controller, current.Record.OperationID)
		case <-ticker.C:
		}
	}
}

func logReferenceBackupCompletion(t *testing.T, ctx context.Context, controller *Runtime, operation store.OperationRecord) {
	t.Helper()
	if operation.Status == protocolstate.OperationSucceeded {
		return
	}
	definition, _ := controller.definitions.Lookup("server.backup")
	validator, ok := definition.(interface {
		ValidateCompletion(context.Context, store.OperationRecord) error
	})
	if ok {
		t.Logf("backup completion check: %v", validator.ValidateCompletion(ctx, operation))
	}
}

// assertReferenceBackupResult checks the typed backup result: a ready server
// resumes by default, so the result reports final_lifecycle_state ready with
// the readiness evidence, and the durable server is ready again.
func assertReferenceBackupResult(t *testing.T, controller *Runtime, backup store.OperationRecord) store.LogicalServer {
	t.Helper()
	schema := "urn:gameserver-controller:" + controller.Schemas.ProtocolVersion() + ":operations:server-backup-result"
	if err := controller.Schemas.ValidateJSON(schema, backup.Result); err != nil {
		t.Fatalf("server.backup result does not match its typed schema: %v", err)
	}
	data := referenceResultData(t, backup)
	if data["final_lifecycle_state"] != string(protocolstate.ServerReady) || data["environment_id"] != referenceEnvironment {
		t.Fatalf("server.backup result state or environment differs from %s ready: %s", referenceEnvironment, backup.Result)
	}
	if _, ok := data["readiness_assertion"].(map[string]any); !ok {
		t.Fatalf("resumed server.backup result lacks readiness_assertion: %s", backup.Result)
	}
	server, err := controller.Store.GetLogicalServer(referenceEnvironment, referenceServer)
	if err != nil || server.Record.LifecycleState != protocolstate.ServerReady {
		t.Fatalf("durable lifecycle state = %q, %v; want ready", server.Record.LifecycleState, err)
	}
	return server.Record
}

// resumedBackupGeneration is the generation lifecycle section 6 requires once
// the backed-up server resumes: the captured generation stays in the manifest
// and the running server writes under a new, operation-bound generation.
func resumedBackupGeneration(operationID, captured string) string {
	digest := sha256.Sum256([]byte("server.backup\x00" + operationID + "\x00" + captured))
	return "generation-" + hex.EncodeToString(digest[:16])
}
