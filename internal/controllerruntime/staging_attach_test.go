package controllerruntime

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

func stagingAttachmentFixture(t *testing.T) (config.Config, StagingAttachmentRequest) {
	t.Helper()
	f := prepareReferenceFixture(t)
	configText := f.configText(t, false)
	configText = replaceReferenceConfig(t, configText, f.processAdapterYAML(t, referenceHosting, "hosting", false),
		"  - {id: "+referenceHosting+", category: hosting}")
	configText = replaceReferenceConfig(t, configText, "classification: staging, production_backup_access: read_only", "classification: staging, production_backup_access: none")
	configText, _, found := strings.Cut(configText, "    network: {join_mode: none}")
	if !found {
		t.Fatal("reference fixture has no network header")
	}
	configText += `    lifecycle:
      require_verified_backup_before_destroy: true
      require_approval_for_destroy: true
    staging_attachment:
      endpoint: https://pve.example.invalid:8006/api2/json
      node: stage-node
      vm_id: 101
      vm_name: rehearsal-paper
      unit_id: paper-reference.service
      release_id: paper-reference-1
      proxmox_token_ref: systemd-credential://stage-proxmox
`
	return f.load(t, configText), StagingAttachmentRequest{ConfigPath: f.configPath, ServerID: referenceServer}
}

func TestStagingAttachmentPreviewUsesSignedReleaseWithoutOpeningStore(t *testing.T) {
	value, request := stagingAttachmentFixture(t)
	plan, err := prepareStagingAttachment(value, request)
	if err != nil {
		t.Fatal(err)
	}
	result, err := RunStagingAttachment(t.Context(), value, request, Options{})
	if err != nil || result.Status != "preview" || result.Confirmation == "" {
		t.Fatalf("preview = %+v, %v", result, err)
	}
	checkAttachmentPreviewTarget(t, result, plan)
	if _, err := os.Stat(plan.dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preview touched the database path: %v", err)
	}
	if len(plan.pins) != 1 || plan.pins["server-jar"] != referenceArtifactChecksum()["digest"] {
		t.Fatal("preview did not load the exact signed artifact")
	}
	value.Servers[0].StagingAttachment.VMName = "changed-guest"
	request.Confirmation = result.Confirmation
	_, err = RunStagingAttachment(t.Context(), value, request, Options{})
	if err == nil || err.Error() != "staging attachment confirmation does not match this preview" {
		t.Fatalf("changed target = %v, want stale preview refusal", err)
	}
}

func checkAttachmentPreviewTarget(t *testing.T, result StagingAttachmentResult, plan stagingAttachmentPlan) {
	t.Helper()
	if result.Node != "stage-node" || result.VMID != 101 || result.ReleaseID != referenceRelease {
		t.Fatalf("preview does not bind the configured guest and release: %+v", result)
	}
	if result.Endpoint != plan.settings.Endpoint || result.DatabasePath != plan.dbPath {
		t.Fatalf("preview omitted the endpoint or staging database path: %+v", result)
	}
}

func TestStagingAttachmentRefusesMixedConfiguration(t *testing.T) {
	value, request := stagingAttachmentFixture(t)
	other := value.Servers[0]
	other.ID, other.EnvironmentID, other.StagingAttachment = "unrelated", "unused-production", nil
	value.Servers = append(value.Servers, other)
	_, err := RunStagingAttachment(t.Context(), value, request, Options{})
	if err == nil || err.Error() != "staging attachment requires a dedicated single-environment controller configuration" {
		t.Fatalf("mixed environment = %v", err)
	}
}

func TestStagingAttachmentPinsObserverDefaults(t *testing.T) {
	directory := t.TempDir()
	settings := &ProcessSettings{}
	profile := config.AdapterProfile{Implementation: "process", Settings: settings}
	configured, err := stagingGuestProfile(profile, directory)
	if err != nil {
		t.Fatal(err)
	}
	observer, ok := config.SettingsOf[*ProcessSettings](configured)
	if !ok || observer.WorkingDirectory != directory || observer.StopTimeout != "5s" {
		t.Fatalf("effective process settings = %+v", observer)
	}
	if settings.WorkingDirectory != "" || settings.StopTimeout != "" {
		t.Fatal("the attachment defaults changed the normal process profile")
	}
}

func TestStagingAttachmentRefusesUnsafeObserverSettings(t *testing.T) {
	for _, test := range []struct {
		settings ProcessSettings
		message  string
	}{
		{ProcessSettings{Env: []string{"CREDENTIALS_DIRECTORY=/unused"}}, "staging guest observers cannot receive CREDENTIALS_DIRECTORY"},
		{ProcessSettings{StreamSocketRoot: "/unused"}, "staging guest observers cannot configure a stream socket root"},
		{ProcessSettings{StopTimeout: "6s"}, "staging guest observer stop_timeout cannot exceed 5s"},
	} {
		profile := config.AdapterProfile{Implementation: "process", Settings: &test.settings}
		if _, err := stagingGuestProfile(profile, t.TempDir()); err == nil || err.Error() != test.message {
			t.Errorf("observer settings = %v, want %q", err, test.message)
		}
	}
}
func TestStagingAttachmentStartsOnlySelectedObserversAndChecksCapabilities(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the process adapter checks Unix executable mode bits")
	}
	value, request := stagingAttachmentFixture(t)
	plan, err := prepareStagingAttachment(value, request)
	if err != nil {
		t.Fatal(err)
	}
	// The existing process fixture serves execution observations but does not
	// advertise game.validate_installation. Require a refusal after the actual
	// process handshakes, before any adapter invocation or attachment record.
	err = verifyStagingGuest(t.Context(), plan, Options{ControllerVersion: "test"})
	if err == nil || err.Error() != "guest verification requires the exact read-only game.validate_installation capability" {
		t.Fatalf("process observer verification = %v", err)
	}
}
func TestStagingAttachmentVerifiesBeforeRecordingAndSurvivesReopen(t *testing.T) {
	value, request := stagingAttachmentFixture(t)
	plan, err := prepareStagingAttachment(value, request)
	if err != nil {
		t.Fatal(err)
	}
	seedStagingAttachmentStore(t, plan)
	preview, err := plan.preview()
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	checks := stagingAttachmentChecks{
		proxmox: func(_ context.Context, settings config.StagingAttachment, _ string) error {
			calls = append(calls, "proxmox")
			if settings.VMID != 101 {
				t.Errorf("observed wrong VM: %d", settings.VMID)
			}
			return nil
		},
		guest: func(context.Context, stagingAttachmentPlan, Options) error {
			calls = append(calls, "guest")
			return errors.New("synthetic mismatch")
		},
	}
	if _, err := plan.run(t.Context(), preview.Confirmation, Options{}, checks); err == nil || err.Error() != "synthetic mismatch" {
		t.Fatalf("invalid guest evidence = %v", err)
	}
	assertAttachmentAbsent(t, plan)
	checks.guest = func(context.Context, stagingAttachmentPlan, Options) error {
		calls = append(calls, "guest")
		return nil
	}
	expectHostingRefusalAfterGuest(t, plan, preview.Confirmation, checks)
	calls = nil
	attached, err := plan.run(t.Context(), preview.Confirmation, Options{}, checks)
	if err != nil || attached.Status != "attached" || attached.VerifiedAt == nil {
		t.Fatalf("attachment = %+v, %v", attached, err)
	}
	if strings.Join(calls, ",") != "proxmox,guest,proxmox" {
		t.Fatalf("verification sequence = %v", calls)
	}
	assertPersistedStagingAttachment(t, plan, *attached.VerifiedAt)
}

func expectHostingRefusalAfterGuest(t *testing.T, plan stagingAttachmentPlan, confirmation string, checks stagingAttachmentChecks) {
	t.Helper()
	callCount := 0
	checks.proxmox = func(context.Context, config.StagingAttachment, string) error {
		callCount++
		if callCount == 2 {
			return errors.New("synthetic VM change")
		}
		return nil
	}
	if _, err := plan.run(t.Context(), confirmation, Options{}, checks); err == nil || err.Error() != "synthetic VM change" {
		t.Fatalf("changed VM status after guest evidence = %v", err)
	}
	assertAttachmentAbsent(t, plan)
}
func seedStagingAttachmentStore(t *testing.T, plan stagingAttachmentPlan) {
	t.Helper()
	db, err := store.OpenBolt(plan.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	record := store.OperationRecord{
		OperationID: "define-staging-attachment-test", OperationType: "server.define", ProtocolVersion: plan.schemas.ProtocolVersion(),
		Target:  store.OperationTarget{EnvironmentID: referenceEnvironment, ServerID: referenceServer},
		ActorID: "test-operator", IdempotencyKey: "define-staging-attachment-test",
		RequestFingerprint: "sha256:" + strings.Repeat("a", 64),
		RequestSnapshot:    store.RequestSnapshot{OperationType: "server.define", Parameters: referenceJSON(t, referenceDefinition())},
		Steps:              []store.OperationStep{},
	}
	proof := store.IdempotencyProof{ActiveKeyVersion: "test-v1", Candidates: []store.IdempotencyVerifier{{
		KeyVersion: "test-v1", Digest: make([]byte, 32), BindingDigest: make([]byte, 32),
	}}}
	if _, _, err := db.AcceptOperation(record, proof, []string{store.LogicalServerLockScope(referenceEnvironment, referenceServer)}); err != nil {
		t.Fatal(err)
	}
	finishStagingDefine(t, db, plan, record.OperationID)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func finishStagingDefine(t *testing.T, db *store.BoltStore, plan stagingAttachmentPlan, operationID string) {
	t.Helper()
	define, err := workflow.NewServerDefineDefinition(db)
	if err != nil {
		t.Fatal(err)
	}
	definitions := workflow.NewDefinitions()
	if err := definitions.Register("server.define", define); err != nil {
		t.Fatal(err)
	}
	registry, err := adapter.NewRegistry(plan.schemas)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := workflow.NewEngine(db, registry, plan.schemas, definitions, denyResume{}, time.Second, 1)
	if err != nil {
		t.Fatal(err)
	}
	done, err := engine.Advance(t.Context(), operationID)
	if err != nil || done.Record.Status != protocolstate.OperationSucceeded {
		t.Fatalf("define did not complete: %v, %s", err, done.Record.Status)
	}
}

func assertAttachmentAbsent(t *testing.T, plan stagingAttachmentPlan) {
	t.Helper()
	db, err := store.OpenBoltReadOnly(plan.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.GetStagingAttachment(referenceEnvironment, referenceServer); err == nil {
		t.Fatal("invalid guest evidence was persisted")
	}
}

func assertPersistedStagingAttachment(t *testing.T, plan stagingAttachmentPlan, verifiedAt time.Time) {
	t.Helper()
	db, err := store.OpenBoltReadOnly(plan.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	record, err := db.GetStagingAttachment(referenceEnvironment, referenceServer)
	if err != nil || record.VMID != 101 || !record.VerifiedAt.Equal(verifiedAt) {
		t.Fatalf("reopened attachment = %+v, %v", record, err)
	}
	logical, err := db.GetLogicalServer(referenceEnvironment, referenceServer)
	if err != nil || logical.Record.LifecycleState != protocolstate.ServerUnprovisioned || len(logical.Record.InstanceRef) != 0 {
		t.Fatalf("attachment changed the logical server lifecycle: %+v, %v", logical.Record, err)
	}
}
