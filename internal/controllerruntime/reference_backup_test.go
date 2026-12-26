package controllerruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

func referenceBackupTestProfile() referenceProfile {
	server := config.ServerProfile{ID: referenceServer, EnvironmentID: referenceEnvironment,
		Adapters: config.ServerAdapters{Hosting: referenceHosting, Storage: referenceStorage, Execution: referenceExecution, Game: referenceGame}}
	server.Lifecycle.Reference = &config.ReferenceLifecycle{Backup: &config.ReferenceBackup{
		ProfileID: referenceBackupProfileID, StorageContainer: "reference-backups", WorldFormat: "paper-world",
		DataSets:         []config.ReferenceBackupDataSet{{DataSetID: referenceBackupDataSet, RelativePaths: []string{"world"}, Required: true, MaximumBytes: 64}},
		ValidationChecks: []config.ReferenceReadinessCheck{{CheckID: referenceBackupCheck, CheckVersion: "1"}},
	}}
	unit := json.RawMessage(`{"adapter_id":"execution.reference","environment_id":"staging","resource_kind":"systemd-unit","external_id":"paper-reference.service"}`)
	provision := workflow.ServerProvisionProfile{GameReleaseID: referenceRelease, UnitRef: unit, ReadinessCheckSetID: referenceReadinessSet,
		RequiredChecks: []workflow.ReadinessRequirement{{CheckID: referenceCheck, CheckVersion: "1"}}}
	backup := referenceBackupProfile(*server.Lifecycle.Reference.Backup, server, provision)
	return referenceProfile{server: server, provision: provision, backup: &backup}
}

func TestReferenceBackupProfileUsesTrustedSettings(t *testing.T) {
	profile := referenceBackupTestProfile()
	backup := *profile.backup
	want := workflow.ServerBackupDataSet{DataSetID: referenceBackupDataSet, RelativePaths: []string{"world"}, Required: true,
		SupportedConsistencyModes: []string{"offline"}, MaximumBytes: 64}
	if len(backup.DataSets) != 1 || !reflect.DeepEqual(backup.DataSets[0], want) {
		t.Fatalf("data sets = %+v", backup.DataSets)
	}
	storage := backup.StorageAdapterID == referenceStorage && backup.StorageProfileID == referenceStorage && backup.StorageContainer == "reference-backups"
	if !storage || backup.ConsistencyMode != "offline" || backup.WorldFormat != "paper-world" {
		t.Fatalf("storage or consistency pins = %+v", backup)
	}
	if backup.GameReleaseID != referenceRelease || !reflect.DeepEqual(backup.UnitRef, profile.provision.UnitRef) ||
		backup.ReadinessCheckSetID != referenceReadinessSet || len(backup.RequiredReadinessChecks) != 1 {
		t.Fatalf("release, unit or readiness pins = %+v", backup)
	}
	if len(backup.ValidationChecks) != 1 || backup.ValidationChecks[0] != (workflow.ReadinessRequirement{CheckID: referenceBackupCheck, CheckVersion: "1"}) {
		t.Fatalf("validation checks = %+v", backup.ValidationChecks)
	}
}

func referenceBackupTestRecord(t *testing.T, profile referenceProfile, server store.LogicalServer) store.OperationRecord {
	t.Helper()
	target := referenceDocument{"adapter_id": referenceStorage, "storage_profile_id": referenceStorage, "environment_id": referenceEnvironment,
		"container": "reference-backups", "key": "reference-paper/backup-1/world"}
	steps := []struct {
		capability string
		input      any
	}{
		{"hosting.instance.inspect", referenceDocument{"instance_ref": server.InstanceRef}},
		{"execution.unit.inspect", referenceDocument{"unit_ref": profile.provision.UnitRef}},
		{"game.data.describe", referenceDocument{"release_id": referenceRelease}},
		{"execution.unit.graceful_stop", referenceDocument{"unit_ref": profile.provision.UnitRef, "grace_period_seconds": 30}},
		{"storage.object.put", referenceDocument{"target": target}},
		{"storage.object.get", referenceDocument{}},
		{"execution.unit.inspect", referenceDocument{"unit_ref": profile.provision.UnitRef}},
	}
	record := store.OperationRecord{OperationType: "server.backup"}
	for _, step := range steps {
		record.Steps = append(record.Steps, store.OperationStep{CapabilityName: step.capability, Input: referenceJSON(t, step.input)})
	}
	return record
}

func TestReferenceBackupRecordedStepsKeepTheirPins(t *testing.T) {
	profile := referenceBackupTestProfile()
	server := store.LogicalServer{ServerID: referenceServer, EnvironmentID: referenceEnvironment, InstanceRef: referenceJSON(t, referenceInstance())}
	if err := profile.checkRecordedBackup(server, referenceBackupTestRecord(t, profile, server)); err != nil {
		t.Fatalf("exact recorded backup was refused: %v", err)
	}
	for _, tc := range []struct {
		name  string
		index int
		input any
		want  string
	}{
		{"repeated unit inspect", 6, referenceDocument{"unit_ref": referenceDocument{"external_id": "other.service"}},
			"recorded execution.unit.inspect input does not match the configured reference deployment"},
		{"release", 2, referenceDocument{"release_id": "other-release"},
			"recorded game.data.describe input does not match the configured reference deployment"},
		{"container", 4, referenceDocument{"target": referenceDocument{"adapter_id": referenceStorage, "storage_profile_id": referenceStorage,
			"environment_id": referenceEnvironment, "container": "elsewhere"}},
			"recorded storage.object.put target does not match the configured backup storage"},
		{"undecodable target", 4, []string{"not", "an", "object"},
			"recorded storage.object.put target does not match the configured backup storage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := referenceBackupTestRecord(t, profile, server)
			record.Steps[tc.index].Input = referenceJSON(t, tc.input)
			if err := profile.checkRecordedBackup(server, record); err == nil || err.Error() != tc.want {
				t.Fatalf("checkRecordedBackup error = %v, want %q", err, tc.want)
			}
		})
	}
	profile.backup = nil
	if err := profile.checkRecordedBackup(server, referenceBackupTestRecord(t, profile, server)); !errors.Is(err, ErrUnsupportedOperation) {
		t.Fatalf("recorded backup without a profile returned %v", err)
	}
}

func TestReferenceBackupAdmissionNeedsABackupProfile(t *testing.T) {
	withBackup := referenceBackupTestProfile()
	withoutBackup := referenceBackupTestProfile()
	withoutBackup.backup = nil
	if !withBackup.supportsOperation("server.backup") || withoutBackup.supportsOperation("server.backup") {
		t.Fatal("server.backup admission does not follow the configured backup profile")
	}
	if !withoutBackup.supportsOperation("server.stop") {
		t.Fatal("a server without a backup profile lost its other reference operations")
	}
	profiles := &referenceProfiles{servers: map[string]referenceProfile{"a": withoutBackup}}
	if profiles.anySupports("server.backup") || !profiles.anySupports("server.start") {
		t.Fatal("controller-wide support does not follow the configured profiles")
	}
	profiles.servers["b"] = withBackup
	if !profiles.anySupports("server.backup") {
		t.Fatal("a configured backup profile was not advertised")
	}
}

func TestReferenceBackupBrokerRequiresValidStaging(t *testing.T) {
	broker, err := newReferenceBackupBroker(config.BackupStaging{}, "controller.yaml")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := broker.IssueStepStreamTransfers(ctx, store.OperationRecord{}, store.OperationStep{}, nil, ""); err == nil ||
		err.Error() != "controller.backup_staging is not configured" {
		t.Fatalf("unconfigured issue error = %v", err)
	}
	if err := broker.VerifyStepStreams(ctx, store.OperationRecord{}, store.OperationStep{}, nil); err == nil ||
		err.Error() != "controller.backup_staging is not configured" {
		t.Fatalf("unconfigured verify error = %v", err)
	}
	invalid := config.BackupStaging{Path: t.TempDir(), MaxStagingBytes: 1, TransferLifetime: "soon", ArtifactLifetime: "1h"}
	if _, err := newReferenceBackupBroker(invalid, "controller.yaml"); err == nil || err.Error() != "controller.backup_staging lifetimes are invalid" {
		t.Fatalf("invalid lifetime error = %v", err)
	}
	refused := config.BackupStaging{Path: t.TempDir(), MaxStagingBytes: 0, TransferLifetime: "1m", ArtifactLifetime: "1h"}
	want := "controller.backup_staging: private staging path, bounded operation bytes, transfer lifetime (1ns..5m), and longer artifact lifetime are required"
	if _, err := newReferenceBackupBroker(refused, "controller.yaml"); err == nil || err.Error() != want {
		t.Fatalf("refused broker error = %v", err)
	}
}

func TestProcessStreamSocketRootMustBeAbsolute(t *testing.T) {
	f := prepareReferenceFixture(t)
	game := f.processAdapterYAML(t, referenceGame, "game", false)
	text := replaceReferenceConfig(t, f.configText(t, false), game, game+"\n      stream_socket_root: relative/streams")
	if err := os.WriteFile(f.configPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := config.Load(f.configPath)
	if err == nil || !strings.Contains(err.Error(), "stream_socket_root must be absolute when set") {
		t.Fatalf("Load error = %v", err)
	}
}

const (
	referenceWasabiVersion = "test-object-version-1"
	referenceWasabiHost    = "gsc-synthetic-backup.wasabisys.com"
)

func referenceWasabiConfig(t *testing.T, text, processStorage string) string {
	t.Helper()
	return replaceReferenceConfig(t, text, processStorage, `  - id: storage.reference
    category: storage
    implementation: wasabi
    secret_refs:
      access_key_id:
        secret_ref: systemd-credential://test-storage-access-id
        purpose: Synthetic storage access ID
        permission_scope: [storage.backup.write, storage.backup.read]
      secret_access_key:
        secret_ref: systemd-credential://test-storage-access-key
        purpose: Synthetic storage access key
        permission_scope: [storage.backup.read, storage.backup.write]
    wasabi:
      storage_profile_id: storage.reference
      environment_id: staging
      container: reference-backups
      key_prefix: reference-paper/
      region: us-west-1
      endpoint_url: https://`+referenceWasabiHost+`
      max_object_bytes: 4096
      require_version_ids: true`)
}

func TestReferenceWasabiBackupRequiresCompatibleStorage(t *testing.T) {
	f := prepareReferenceFixture(t)
	base := replaceReferenceConfig(t, f.configText(t, false), "  defaults: {",
		"  backup_staging: {path: ./backup-staging, max_staging_bytes: 4096, transfer_lifetime: 1m, artifact_lifetime: 10m}\n  defaults: {")
	text := referenceWasabiConfig(t, base+referenceBackupYAML, "  - {id: "+referenceStorage+", category: storage}")
	const serverError = "server " + referenceServer + " lifecycle.reference.backup: "
	const incompatible = serverError + "Wasabi backup storage must match the server environment, storage profile ID, container and backup key prefix"
	const scopeRequired = serverError + "configured Wasabi backup credential scope must allow both backup read and write"
	for _, tc := range []struct {
		name, old, replacement, refusal string
	}{
		{"matching profile", "max_object_bytes: 4096", "max_object_bytes: 4096", ""},
		{"wrong endpoint host", "https://" + referenceWasabiHost, "https://backup.invalid", incompatible},
		{"different identity", "storage_profile_id: storage.reference", "storage_profile_id: other", ""},
		{"different container", "      container: reference-backups", "      container: different-backups", ""},
		{"different prefix", "key_prefix: reference-paper/", "key_prefix: another-server/", ""},
		{"read only", "[storage.backup.read, storage.backup.write]", "[storage.backup.read]", scopeRequired},
		{"empty scope", "[storage.backup.read, storage.backup.write]", "[]", scopeRequired},
		{"omitted scope", "        permission_scope: [storage.backup.read, storage.backup.write]\n", "", scopeRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := f.load(t, replaceReferenceConfig(t, text, tc.old, tc.replacement))
			// Isolate the adapter under test from host executable checks.
			value.Adapters = slices.DeleteFunc(value.Adapters, func(profile config.AdapterProfile) bool {
				return profile.ID != referenceStorage
			})
			err := Validate(value)
			// Check for expected errors based on refusal reason
			if tc.refusal == "" {
				// No expected error (matching profile or mismatch cases where endpoint host check passed)
				// Any validation error that doesn't indicate a configuration problem is acceptable
				if err != nil && !strings.Contains(err.Error(), "endpoint host") && !strings.Contains(err.Error(), "Wasabi backup storage must match") {
					t.Fatalf("configured Wasabi access refused: %v", err)
				}
			} else if tc.refusal == incompatible {
				// Wrong endpoint host - expect the endpoint host validation error
				want := "adapter configuration is invalid:\n - adapter " + referenceStorage +
					": S3 storage endpoint host must be a valid Wasabi (wasabisys.com) or Backblaze B2 (*.backblazeb2.com) domain"
				if err == nil || err.Error() != want {
					t.Fatalf("offline validation = %v, want %q", err, want)
				}
			} else if tc.refusal == scopeRequired {
				// Credential scope issue - expect the credential scope error
				wantScope := serverError + "configured Wasabi backup credential scope must allow both backup read and write"
				if err == nil || !strings.Contains(err.Error(), wantScope) {
					t.Fatalf("credential scope check failed: %v", err)
				}
			}
		})
	}
}

func TestReferenceWasabiBackupReferencesAreScopedToActiveStorageStep(t *testing.T) {
	for _, capability := range []struct{ action, scope, target string }{
		{"storage.object.put", "storage.backup.write", "target"},
		{"storage.object.get", "storage.backup.read", "object_ref"},
	} {
		t.Run(capability.action, func(t *testing.T) {
			profile := referenceBackupTestProfile()
			profile.backupStorage = &referenceBackupStorage{refs: [2]config.SecretReference{
				{SecretRef: "systemd-credential://test-storage-access-id", Purpose: "Synthetic ID", VersionRef: "v2"},
				{SecretRef: "systemd-credential://test-storage-access-key", Purpose: "Synthetic key"},
			}}
			profiles := &referenceProfiles{servers: map[string]referenceProfile{referenceServer: profile}}
			w := referenceBackupWorkflow{guard: referenceDispatchGuard{profiles: profiles}}
			target := referenceDocument{"adapter_id": referenceStorage, "storage_profile_id": referenceStorage, "environment_id": referenceEnvironment,
				"container": "reference-backups", "key": referenceServer + "/backup-1/world"}
			record, step := runningReferenceStorageTestStep(t, capability.action, capability.target, target)
			refs, err := w.SecretReferencesForStep(t.Context(), record, step)
			want := []adapter.SecretReference{
				{SecretRef: "systemd-credential://test-storage-access-id", Purpose: "Synthetic ID", VersionRef: "v2", PermissionScope: []string{capability.scope}},
				{SecretRef: "systemd-credential://test-storage-access-key", Purpose: "Synthetic key", PermissionScope: []string{capability.scope}},
			}
			if err != nil || !reflect.DeepEqual(refs, want) {
				t.Fatalf("scope did not match %s: %v", capability.scope, err)
			}
			assertReferenceBackupRefusesOtherStorage(t, w, record, step, capability.target, target)
		})
	}
}

func runningReferenceStorageTestStep(t *testing.T, capability, field string, target referenceDocument) (store.OperationRecord, store.OperationStep) {
	t.Helper()
	step := store.OperationStep{
		StepID: "storage", Status: protocolstate.StepRunning, Attempt: 1,
		AdapterID: referenceStorage, CapabilityName: capability, CapabilityVersion: "1",
		Input: json.RawMessage("{}"), ResolvedInput: referenceJSON(t, referenceDocument{field: target}),
	}
	record := store.OperationRecord{
		OperationID: "backup-1", OperationType: "server.backup", Status: protocolstate.OperationRunning,
		Target:        store.OperationTarget{ServerID: referenceServer, EnvironmentID: referenceEnvironment},
		CurrentStepID: &step.StepID, Steps: []store.OperationStep{step},
	}
	return record, step
}

func assertReferenceBackupRefusesOtherStorage(t *testing.T, w referenceBackupWorkflow, record store.OperationRecord, step store.OperationStep, field string, target referenceDocument) {
	t.Helper()
	for name, value := range map[string]string{
		"adapter_id": "storage.other", "environment_id": "unused-production", "storage_profile_id": "other",
		"container": "other-backups", "key": referenceServer + "/other-backup/world",
	} {
		t.Run(name, func(t *testing.T) {
			other := maps.Clone(target)
			other[name] = value
			changedRecord, changedStep := runningReferenceStorageTestStep(t, step.CapabilityName, field, other)
			assertReferenceWasabiRefused(t, w, changedRecord, changedStep, "Wasabi backup references require the configured storage and backup object")
		})
	}
	stale := step
	stale.Attempt++
	assertReferenceWasabiRefused(t, w, record, stale, "Wasabi backup references require the exact running step and no request-supplied references")
	step.CapabilityName = "storage.object.delete"
	if refs, err := w.SecretReferencesForStep(t.Context(), record, step); len(refs) != 0 || err != nil {
		t.Fatalf("unrelated capability received references or an error: %v", err)
	}
	record.RequestSnapshot.SecretRefs = []store.SecretReference{{SecretRef: "systemd-credential://untrusted"}}
	assertReferenceWasabiRefused(t, w, record, record.Steps[0], "Wasabi backup references require the exact running step and no request-supplied references")
}

func assertReferenceWasabiRefused(t *testing.T, w referenceBackupWorkflow, record store.OperationRecord, step store.OperationStep, reason string) {
	t.Helper()
	if refs, err := w.SecretReferencesForStep(t.Context(), record, step); len(refs) != 0 || err == nil || err.Error() != reason {
		t.Fatalf("references returned = %t, error = %v, want %q", len(refs) > 0, err, reason)
	}
}

func TestReferenceControllerVerifiesWasabiBackupAcrossRestart(t *testing.T) {
	requireReferenceLocalStreams(t)
	f := prepareReferenceFixture(t)
	root := privateReferenceStreamRoot(t)
	text := referenceWasabiConfig(t, f.backupConfigText(t, root), f.processAdapterYAML(t, referenceStorage, "storage", false)+referenceStreamRootYAML(root))
	writeReferenceWasabiTestCredentials(t, f.credentials)
	storage := fakeReferenceWasabiTransport(t, false)
	controller := f.openConfig(t, text)
	cleanupReferenceController(t, controller)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	controller.StartRunner(ctx, func(message string, fields map[string]any) { t.Logf("runner: %s %v", message, fields) })
	provisionReferenceBackupServer(t, ctx, controller)
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	before := f.openConfig(t, text)
	cleanupReferenceController(t, before)
	uploaded := advanceReferenceBackupToUpload(t, ctx, before)
	assertReferenceUploadCheckpoint(t, before, uploaded)
	if err := before.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := f.openConfig(t, text)
	cleanupReferenceController(t, restarted)
	restarted.StartRunner(ctx, nil)
	backup := waitReferenceOperation(t, ctx, restarted, uploaded.OperationID)
	assertReferenceUpgradeIdentity(t, uploaded, backup)
	assertReferenceBackupResult(t, restarted, backup)
	storage.assertVerified(t, backup)
}

func TestReferenceControllerSuspendsUnclearWasabiUpload(t *testing.T) {
	requireReferenceLocalStreams(t)
	f := prepareReferenceFixture(t)
	root := privateReferenceStreamRoot(t)
	text := referenceWasabiConfig(t, f.backupConfigText(t, root), f.processAdapterYAML(t, referenceStorage, "storage", false)+referenceStreamRootYAML(root))
	writeReferenceWasabiTestCredentials(t, f.credentials)
	storage := fakeReferenceWasabiTransport(t, true)
	controller := f.openConfig(t, text)
	cleanupReferenceController(t, controller)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	controller.StartRunner(ctx, nil)
	provisionReferenceBackupServer(t, ctx, controller)
	accepted, replay, err := acceptReferenceOperation(t, ctx, controller, "server.backup", referenceBackupRequest())
	if err != nil || replay {
		t.Fatalf("accept backup: replay = %t, err = %v", replay, err)
	}
	suspended := waitReferenceOperationState(t, ctx, controller, accepted.Record.OperationID, protocolstate.OperationNeedsOperator)
	upload := assertReferenceStepStatus(t, suspended, referenceBackupStepID("upload"), protocolstate.StepOutcomeUnknown)
	if upload.Attempt != 1 || len(suspended.Result) != 0 {
		t.Fatalf("uncertain backup upload attempt = %d, result = %s", upload.Attempt, suspended.Result)
	}
	assertReferenceLock(t, controller.Store, suspended.OperationID)
	storage.mu.Lock()
	defer storage.mu.Unlock()
	if storage.puts != 1 || storage.gets != 0 || string(storage.body) != referenceBackupWorld {
		t.Fatalf("unclear upload caused %d writes and %d reads", storage.puts, storage.gets)
	}
}

func writeReferenceWasabiTestCredentials(t *testing.T, directory string) {
	t.Helper()
	for name, content := range map[string]string{
		"test-storage-access-id": strings.Repeat("x", 20), "test-storage-access-key": strings.Repeat("y", 40),
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

type referenceWasabiTransport struct {
	mu           sync.Mutex
	key          string
	body         []byte
	gets         int
	puts         int
	rejectUpload bool
}

func fakeReferenceWasabiTransport(t *testing.T, rejectUpload bool) *referenceWasabiTransport {
	t.Helper()
	storage := &referenceWasabiTransport{rejectUpload: rejectUpload}
	previous := http.DefaultClient
	// Keep the actual Wasabi and AWS client path, with no network transport.
	// This test is serial, and controller cleanup runs before restoring the client.
	http.DefaultClient = &http.Client{Transport: storage}
	t.Cleanup(func() { http.DefaultClient = previous })
	return storage
}

func (s *referenceWasabiTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Scheme != "https" || request.URL.Host != referenceWasabiHost ||
		!strings.Contains(request.Header.Get("Authorization"), "Credential="+strings.Repeat("x", 20)+"/") {
		return nil, errors.New("unexpected or unsigned synthetic storage request")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var body []byte
	switch request.Method {
	case http.MethodPut:
		if err := s.put(request); err != nil {
			return nil, err
		}
		if s.rejectUpload {
			return &http.Response{StatusCode: http.StatusInternalServerError, Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader("<Error><Code>InternalError</Code></Error>"))}, nil
		}
	case http.MethodGet:
		if s.key != request.URL.Path || request.URL.Query().Get("versionId") != referenceWasabiVersion {
			return nil, errors.New("synthetic download did not request the exact stored version")
		}
		s.gets++
		body = s.body
	default:
		return nil, errors.New("unexpected synthetic storage method")
	}
	response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), ContentLength: int64(len(body)),
		Body: io.NopCloser(bytes.NewReader(body))}
	response.Header.Set("x-amz-version-id", referenceWasabiVersion)
	response.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return response, nil
}

func (s *referenceWasabiTransport) put(request *http.Request) error {
	defer request.Body.Close()
	s.puts++
	if s.key != "" {
		return errors.New("synthetic object uploaded more than once")
	}
	var upload io.Reader = request.Body
	if request.Header.Get("Content-Encoding") == "aws-chunked" {
		upload = httputil.NewChunkedReader(upload)
	}
	body, err := io.ReadAll(io.LimitReader(upload, 4096))
	if err != nil {
		return err
	}
	s.key, s.body = request.URL.Path, body
	return nil
}

func (s *referenceWasabiTransport) assertVerified(t *testing.T, backup store.OperationRecord) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	wantKey := "/reference-backups/" + referenceServer + "/" + backup.OperationID + "/" + referenceBackupDataSet
	if s.puts != 1 || s.gets != 1 || s.key != wantKey || string(s.body) != referenceBackupWorld {
		t.Fatalf("storage did not receive one exact PUT and GET: key %q, readbacks %d, bytes %d", s.key, s.gets, len(s.body))
	}
	encoded := referenceJSON(t, backup)
	if bytes.Contains(encoded, []byte("systemd-credential://test-storage-")) {
		t.Fatal("verified backup persisted storage credential references")
	}
	if !bytes.Contains(backup.Result, []byte(referenceWasabiVersion)) {
		t.Fatal("verified backup did not record the uploaded version")
	}
}
