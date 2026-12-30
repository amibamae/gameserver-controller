package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/simulation"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// stagedProvision is a provision that restores one exact backup object
// through a storage readback planned before the provider create.
type stagedProvision struct {
	provisionPlanFixture
	resolver *staticProvisionBackupResolver
	broker   *FileServerBackupTransferBroker
	storage  *stagedRestoreStorage
}

func newStagedProvision(t *testing.T) *stagedProvision {
	t.Helper()
	f := newProvisionPlanFixture(t)
	resolver, _ := provisionRestoreSetup(t, &f)
	broker := brokerR3New(t, 128)
	storage := registerStagedStorage(t, f.registry, f.schemas.ProtocolVersion(), &stagedRestoreStorage{data: resolver.data}, f.profile.BackupStorageAdapterID)
	configured, err := f.workflow.WithStagedReadbacks(broker)
	if err != nil {
		t.Fatal(err)
	}
	f.workflow = configured
	f.operation.Steps, err = configured.BuildPlan(t.Context(), f.operation)
	if err != nil {
		t.Fatal(err)
	}
	return &stagedProvision{provisionPlanFixture: f, resolver: resolver, broker: broker, storage: storage}
}

// compatible records a passed compatibility check for the planned backup.
func (p *stagedProvision) compatible(t *testing.T) {
	t.Helper()
	index := provisionStepIndex(p.operation, provisionCompatibilityStep)
	p.operation.Steps[index].Status = protocolstate.StepSucceeded
	p.operation.Steps[index].Output = provisionCompatibleOutput(t, p.operation.Steps[index], time.Now().UTC())
}

// claim marks the readback as the running attempt the engine dispatches.
func (p *stagedProvision) claim() store.OperationStep {
	step := &p.operation.Steps[provisionStepIndex(p.operation, restoreReadbackStepID(0))]
	step.Status, step.Attempt = protocolstate.StepRunning, 1
	p.operation.Status, p.operation.CurrentStepID = protocolstate.OperationRunning, &step.StepID
	return *step
}

func (p *stagedProvision) engine(t *testing.T) *Engine {
	t.Helper()
	definitions := NewDefinitions()
	if err := definitions.Register("server.provision", p.workflow); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(p.store, p.registry, p.schemas, definitions, &testResumeAuthorizer{}, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

func TestProvisionReadbackIsPlannedBeforeTheProviderCreate(t *testing.T) {
	p := newStagedProvision(t)
	want := []string{provisionCompatibilityStep, restoreReadbackStepID(0), provisionCreateStep}
	var got []string
	for _, step := range p.operation.Steps[:3] {
		got = append(got, step.StepID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("first planned steps = %v, want %v", got, want)
	}
	readback := p.operation.Steps[1]
	if !equalJSON(stepField(readback.Input, "object_ref"), p.resolver.object) || readback.AdapterID != "storage.fake" {
		t.Fatalf("readback = %s through %s, want the exact object %s", readback.Input, readback.AdapterID, p.resolver.object)
	}
	if err := validateRestoreReadbackPlan(readback, provisionReadbackManifest(t, p), "storage.fake"); err != nil {
		t.Fatal(err)
	}
}

func provisionReadbackManifest(t *testing.T, p *stagedProvision) provisionBackupManifest {
	t.Helper()
	source, err := p.workflow.persistedProvisionBackup(t.Context(), p.operation, operationStep(p.operation, provisionRestoreStep))
	if err != nil {
		t.Fatal(err)
	}
	return source.manifest
}

func TestProvisionReadbackPlanningLimits(t *testing.T) {
	t.Run("needs a workflow and broker", func(t *testing.T) {
		const want = "provision workflow and readback staging broker are required"
		if _, err := (*ServerProvisionWorkflow)(nil).WithStagedReadbacks(&FileServerBackupTransferBroker{}); provisionErrText(err) != want {
			t.Fatalf("nil workflow = %v, want %q", err, want)
		}
		if _, err := (&ServerProvisionWorkflow{}).WithStagedReadbacks(nil); provisionErrText(err) != want {
			t.Fatalf("nil broker = %v, want %q", err, want)
		}
	})
	t.Run("a provision without a backup reads nothing", func(t *testing.T) {
		p := newStagedProvision(t)
		p.operation.RequestSnapshot.Parameters = p.request
		steps, err := p.workflow.BuildPlan(t.Context(), p.operation)
		if err != nil || slices.ContainsFunc(steps, isRestoreReadback) {
			t.Fatalf("plain provision plan = %v, %v; want no readback", steps, err)
		}
	})
	t.Run("the storage adapter must be registered", func(t *testing.T) {
		f, _ := provisionR3RestoreFixture(t)
		configured, err := f.workflow.WithStagedReadbacks(brokerR3New(t, 128))
		if err != nil {
			t.Fatal(err)
		}
		if steps, err := configured.BuildPlan(t.Context(), f.operation); err == nil || steps != nil {
			t.Fatalf("plan without a storage adapter = %v, %v; want a refusal", steps, err)
		}
	})
	t.Run("the plan must create an instance", func(t *testing.T) {
		p := newStagedProvision(t)
		plan := provisionPlan{profile: p.profile, backupManifest: mustMarshal(t, provisionReadbackManifest(t, p))}
		plan.request.RestoreBackup = "backup-123"
		_, err := p.workflow.insertProvisionReadbacks(plan, nil)
		if want := "provision plan has no provider create after its backup readbacks"; provisionErrText(err) != want {
			t.Fatalf("plan without a create = %v, want %q", err, want)
		}
		plan.backupManifest = json.RawMessage("[")
		_, err = p.workflow.insertProvisionReadbacks(plan, nil)
		if want := "decode verified restore manifest"; provisionErrText(err) != want {
			t.Fatalf("undecodable manifest = %v, want %q", err, want)
		}
	})
}

func TestProvisionReadbackPreconditions(t *testing.T) {
	create := func(p *stagedProvision) *store.OperationStep {
		return &p.operation.Steps[provisionStepIndex(p.operation, provisionCreateStep)]
	}
	for _, test := range []struct {
		name   string
		change func(*testing.T, *stagedProvision)
		want   string
	}{
		{"compatible backup", nil, ""},
		{"no staging broker", func(_ *testing.T, p *stagedProvision) { p.workflow.readbacks = nil },
			"planned restore readback requires the staging broker and a trusted backup resolver"},
		{"no backup resolver", func(_ *testing.T, p *stagedProvision) { p.workflow.backups = nil },
			"planned restore readback requires the staging broker and a trusted backup resolver"},
		{"after the provider create", func(_ *testing.T, p *stagedProvision) { create(p).Attempt = 1 },
			"backup readback must finish before the provider create"},
		{"an attached instance", func(_ *testing.T, p *stagedProvision) {
			p.workflow.servers = provisionR3Servers{LifecycleOperationStore: p.workflow.servers, change: func(server *store.LogicalServer) {
				server.InstanceRef = json.RawMessage(provisionTestInstance)
			}}
		}, "backup readback must finish before the provider create"},
		{"no recorded backup", func(_ *testing.T, p *stagedProvision) {
			p.operation.Steps[provisionStepIndex(p.operation, provisionRestoreStep)].Input = json.RawMessage("{}")
		}, "persisted restore input has no verified source backup"},
		{"unchecked compatibility", func(_ *testing.T, p *stagedProvision) { p.operation.Steps[0].Status = protocolstate.StepPending },
			"backup readback requires a complete compatible-backup result"},
		{"changed backup record", func(t *testing.T, p *stagedProvision) {
			document := decodeBackupDocument(t, p.resolver.result)
			document.operationData["verified_at"] = "2026-11-02T00:05:00Z"
			p.resolver.result = document.encode(t)
		}, "the verified backup record changed after planning"},
		{"another object version", func(_ *testing.T, p *stagedProvision) {
			p.operation.Steps[1].Input = provisionR3MustChange(p.operation.Steps[1].Input, func(input map[string]any) {
				input["object_ref"].(map[string]any)["version_id"] = "object-version-2"
			})
		}, "restore readback differs from the exact manifest object and storage adapter"},
		{"an unplanned object", func(_ *testing.T, p *stagedProvision) { p.operation.Steps[1].StepID = restoreReadbackStepID(1) },
			"restore readback does not name a planned manifest object"},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newStagedProvision(t)
			p.compatible(t)
			if test.change != nil {
				test.change(t, p)
			}
			if got := provisionErrText(p.workflow.CheckPreconditions(t.Context(), p.operation, p.operation.Steps[1])); got != test.want {
				t.Fatalf("readback precondition = %q, want %q", got, test.want)
			}
		})
	}
}

func TestProvisionReadbackSecretReferences(t *testing.T) {
	trusted := testRestoreReadbackRefs()
	requested := []store.SecretReference{{SecretRef: "systemd-credential://request-reader", Purpose: "Read backup"}}
	for _, test := range []struct {
		name   string
		change func(*stagedProvision, *store.OperationStep)
		want   string
	}{
		{"exact running attempt", nil, ""},
		{"another attempt", func(_ *stagedProvision, step *store.OperationStep) { step.Attempt = 2 },
			"restore storage references require the exact running readback attempt"},
		{"another target", func(p *stagedProvision, _ *store.OperationStep) { p.operation.Target.ServerID = "missing" },
			store.ErrLogicalServerNotFound.Error()},
		{"request references", func(p *stagedProvision, _ *store.OperationStep) { p.operation.RequestSnapshot.SecretRefs = requested },
			"restore readback cannot use request-supplied secret references"},
		{"incompatible backup", func(p *stagedProvision, _ *store.OperationStep) {
			p.operation.Steps[0].Status = protocolstate.StepFailed
		},
			"backup readback requires a complete compatible-backup result"},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newStagedProvision(t)
			p.compatible(t)
			profile := p.profile
			profile.ReadbackSecretRefs = trusted
			p.workflow.profiles = &staticProvisionProfileResolver{profile: profile}
			step := p.claim()
			if test.change != nil {
				test.change(p, &step)
			}
			refs, err := p.workflow.SecretReferencesForStep(t.Context(), p.operation, step)
			if provisionErrText(err) != test.want {
				t.Fatalf("references error = %v, want %q", err, test.want)
			}
			if wantRefs := test.want == ""; wantRefs != (len(refs) == 1) || (wantRefs && refs[0].SecretRef != trusted[0].SecretRef) {
				t.Fatalf("references = %+v, want the trusted storage reference only without an error", refs)
			}
		})
	}
}

func TestProvisionReadbackReconcilesAsARetryAndValidatesItsResult(t *testing.T) {
	p := newStagedProvision(t)
	step := p.operation.Steps[1]
	if resolution, err := p.workflow.Reconcile(t.Context(), p.operation, step); err != nil || resolution.State != ResolutionSafeToRetry {
		t.Fatalf("interrupted readback = %+v, %v; want a safe retry", resolution, err)
	}
	result := adapter.InvokeResult{Outcome: adapter.OutcomeCompleted, Output: json.RawMessage("{}")}
	want := "restore readback result does not match the exact planned object, size and checksum"
	if err := p.workflow.ValidateReadOnlyStepResult(step, result); provisionErrText(err) != want {
		t.Fatalf("mismatched readback result = %v, want %q", err, want)
	}
	if _, err := (&ServerProvisionWorkflow{backups: p.resolver}).StreamTransfersForStep(t.Context(), p.operation, step, time.Now().Add(time.Minute)); provisionErrText(err) != "planned restore readback requires the staging broker" {
		t.Fatalf("readback stream without a broker = %v", err)
	}
}

// A completed readback can become unusable before the provider create.
// Exercise both integrity loss and the broker's normal expiry sweep.
func TestProvisionRefusesUnusableStagedBytesBeforeTheCreate(t *testing.T) {
	t.Run("corrupt", func(t *testing.T) {
		checkUnusableProvisionReadback(t, func(_ *FileServerBackupTransferBroker, path string) {
			if err := os.WriteFile(path, []byte("worldDATA"), 0o600); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("expired", func(t *testing.T) {
		checkUnusableProvisionReadback(t, func(broker *FileServerBackupTransferBroker, path string) {
			expireProvisionReadback(t, broker, path)
		})
	})
}

func expireProvisionReadback(t *testing.T, broker *FileServerBackupTransferBroker, path string) {
	t.Helper()
	removed, err := broker.SweepExpired(time.Now().Add(broker.artifactLifetime + time.Minute))
	if err != nil || removed != 1 {
		t.Fatalf("expired staging sweep = %d, %v, want one removal", removed, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged bytes after expiry = %v, want absent", err)
	}
}

// An expired readback must block a new create, but it cannot cancel
// reconciliation of a create that may already be billable.
func TestProvisionReconcilesLostCreateAfterStagingExpires(t *testing.T) {
	p, engine, path := provisionWithVerifiedReadback(t)
	f := p.provisionPlanFixture
	provisionR3Reply(t, f.hosting, "hosting.instance.create", fakeadapter.Reply{Err: simulation.ErrTimeout})
	unknown, err := engine.Advance(t.Context(), p.operation.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	want := provisionFaultState{Operation: protocolstate.OperationReconciling, Step: protocolstate.StepOutcomeUnknown,
		ErrorCode: "core.adapter.outcome_unknown", Creates: 1, Capacity: store.CapacityCreateOutcomeUnknown}
	if got := provisionFaultSnapshot(t, f, unknown); got != want {
		t.Fatalf("lost create = %+v, want %+v", got, want)
	}

	expireProvisionReadback(t, p.broker, path)
	// The inventory observation must postdate the capacity reservation.
	scriptProvisionAfterLostCreate(t, f)
	failed := requireUnusableReadbackFailure(t, p, engine)
	want = provisionFaultState{Operation: protocolstate.OperationFailed, Step: protocolstate.StepSucceeded,
		ErrorCode: "core.restore.readback_unusable", Creates: 1, Lookups: 1, Capacity: store.CapacityActive, InstanceRef: provisionR3InstanceRef}
	if got := provisionFaultSnapshot(t, f, failed); got != want {
		t.Fatalf("lookup after expiry = %+v, want %+v", got, want)
	}
	for _, call := range f.game.Calls() {
		if call.Params.Capability == "game.restore" {
			t.Fatal("dispatched a restore after staging expired")
		}
	}
	if calls := len(f.execution.Calls()); calls != 0 {
		t.Fatalf("execution calls after expiry = %d, want none", calls)
	}
}

// Reuse only the adapter replies. The engine must persist the create,
// observe capacity, and reach the restore guard on its own.
func scriptProvisionAfterLostCreate(t *testing.T, f provisionPlanFixture) {
	t.Helper()
	sample := provisionR3Complete(t, true).operation
	provisionR3Reply(t, f.hosting, "hosting.instance.find_by_resource_key", provisionLookupReply(t, f, true, provisionR3InstanceRef))
	for _, id := range []string{provisionWaitStep, provisionBootstrapStep, provisionBootstrapInspect, provisionInstallStep} {
		step := operationStep(sample, id)
		target := f.hosting
		if id == provisionInstallStep {
			target = f.game
		}
		provisionR3Reply(t, target, step.CapabilityName, provisionR3Completed1(adapter.OutcomeCompleted, step.Output))
	}
}

func provisionWithVerifiedReadback(t *testing.T) (*stagedProvision, *Engine, string) {
	t.Helper()
	p := newStagedProvision(t)
	if _, _, err := p.store.AcceptOperation(p.operation, testProof(45), []string{store.LogicalServerLockScope(provisionTestEnv, provisionTestServer)}); err != nil {
		t.Fatal(err)
	}
	applyScenarioScripts(t, []scenarioScript{{p.game, "game.compatibility.check",
		[]json.RawMessage{provisionCompatibleOutput(t, p.operation.Steps[0], time.Now().UTC())}}}, time.Now().UTC())
	scriptStagedRestoreReadback(t, p.storage, p.operation.Steps[1], "object-version-1", stagedRestoreCase{})
	engine := p.engine(t)
	readback := advanceToProvisionReadback(t, engine, p.operation.OperationID)
	path, _ := brokerR3Paths(t, p.broker, p.operation.OperationID, readback, readback.StepID)
	return p, engine, path
}

func checkUnusableProvisionReadback(t *testing.T, invalidate func(*FileServerBackupTransferBroker, string)) {
	t.Helper()
	p, engine, path := provisionWithVerifiedReadback(t)
	invalidate(p.broker, path)
	requireUnusableReadbackFailure(t, p, engine)
	if calls := len(p.hosting.Calls()); calls != 0 {
		t.Fatalf("hosting was called %d times, want none", calls)
	}
	if _, err := p.store.GetCapacityReservation(p.operation.OperationID); !errors.Is(err, store.ErrCapacityNotFound) {
		t.Fatalf("capacity after the refusal = %v, want none reserved", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged bytes after the finished operation = %v, want them removed", err)
	}
}

func requireUnusableReadbackFailure(t *testing.T, p *stagedProvision, engine *Engine) store.StoredOperation {
	t.Helper()
	finished, err := engine.Run(t.Context(), p.operation.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if finished.Record.Status != protocolstate.OperationFailed || stepFieldString(finished.Record.Error, "code") != "core.restore.readback_unusable" {
		t.Fatalf("provision from unusable staged bytes = %s %s", finished.Record.Status, finished.Record.Error)
	}
	const want = "Verified staged backup bytes are unavailable. No restore write was attempted."
	if got := stepFieldString(finished.Record.Error, "message"); got != want {
		t.Fatalf("refusal message = %q, want %q", got, want)
	}
	if _, err := p.store.GetResourceLock(store.LogicalServerLockScope(provisionTestEnv, provisionTestServer)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("lock after the refusal = %v, want released", err)
	}
	return finished
}

func advanceToProvisionReadback(t *testing.T, engine *Engine, operationID string) store.OperationStep {
	t.Helper()
	for range 6 {
		current, err := engine.Advance(t.Context(), operationID)
		if err != nil {
			t.Fatal(err)
		}
		if readback := operationStep(current.Record, restoreReadbackStepID(0)); readback.Status == protocolstate.StepSucceeded {
			return readback
		}
	}
	t.Fatal("provision never finished its backup readback")
	return store.OperationStep{}
}

func TestProvisionStagedSourceChecks(t *testing.T) {
	p := newStagedProvision(t)
	if err := p.workflow.checkProvisionStagedSources(t.Context(), p.operation); !errors.Is(err, errRestoreReadbackUnavailable) {
		t.Fatalf("missing staged bytes = %v, want unavailable readback evidence", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.workflow.checkProvisionStagedSources(canceled, p.operation); !errors.Is(err, context.Canceled) || errors.Is(err, errRestoreReadbackUnavailable) {
		t.Fatalf("canceled check = %v, want only the cancellation", err)
	}
	p.workflow.readbacks = nil
	if err := p.workflow.checkProvisionStagedSources(t.Context(), p.operation); provisionErrText(err) != "planned restore readback requires the staging broker" {
		t.Fatalf("missing broker = %v", err)
	}
}

func TestProvisionBackupRefusals(t *testing.T) {
	p := newStagedProvision(t)
	unusable := errRestoreReadbackUnavailable
	for _, test := range []struct {
		name     string
		stepID   string
		attempt  int
		passed   bool
		cause    error
		wantCode string
	}{
		{"incompatible before the readback", restoreReadbackStepID(0), 0, false, nil, "core.restore.incompatible"},
		{"incompatible before the create", provisionCreateStep, 0, false, nil, "core.restore.incompatible"},
		{"unusable bytes before the create", provisionCreateStep, 0, true, unusable, "core.restore.readback_unusable"},
		{"unusable bytes before the restore", provisionRestoreStep, 0, true, unusable, "core.restore.readback_unusable"},
		{"unusable bytes after a dispatched restore", provisionRestoreStep, 1, true, unusable, ""},
		{"another failure", provisionRestoreStep, 0, true, errors.New("other"), ""},
		{"no capacity before the create", provisionCreateStep, 0, true, errProvisionCapacityUnavailable, "core.capacity.unavailable"},
		{"no capacity after a dispatched create", provisionCreateStep, 1, true, errProvisionCapacityUnavailable, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			operation := p.operation
			operation.Steps = slices.Clone(p.operation.Steps)
			if test.passed {
				operation.Steps[0].Output = json.RawMessage(`{"compatibility_status":"compatible"}`)
			}
			step := operationStep(operation, test.stepID)
			step.Attempt = test.attempt
			resolution, err := p.workflow.HandlePreconditionFailure(t.Context(), operation, step, test.cause)
			wantState := ResolutionDefinitiveError
			if test.wantCode == "" {
				wantState = ResolutionNeedsOperator
			}
			if err != nil || resolution.State != wantState || stepFieldString(resolution.Error, "code") != test.wantCode {
				t.Fatalf("refusal = %v %s, %v; want %v %q", resolution.State, resolution.Error, err, wantState, test.wantCode)
			}
		})
	}
}

func TestProvisionProjectsBackupVerificationAndRestoring(t *testing.T) {
	p := newStagedProvision(t)
	p.operation.Status = protocolstate.OperationRunning
	for _, test := range []struct {
		name    string
		from    protocolstate.ServerState
		status  protocolstate.OperationStatus
		change  func(step func(string) *store.OperationStep)
		want    protocolstate.ServerState
		wantErr string
	}{
		{"destroyed while the backup is read", protocolstate.ServerDestroyed, protocolstate.OperationRunning, nil, protocolstate.ServerDestroyed, ""},
		{"destroyed when the read fails", protocolstate.ServerDestroyed, protocolstate.OperationFailed, nil, protocolstate.ServerDestroyed, ""},
		{"provisioning once the create is claimed", protocolstate.ServerDestroyed, protocolstate.OperationRunning,
			func(step func(string) *store.OperationStep) { step(provisionCreateStep).Attempt = 1 }, protocolstate.ServerProvisioning, ""},
		{"preparing until the restore starts", protocolstate.ServerPreparing, protocolstate.OperationRunning, nil, protocolstate.ServerPreparing, ""},
		{"restoring once the restore starts", protocolstate.ServerPreparing, protocolstate.OperationRunning,
			func(step func(string) *store.OperationStep) {
				step(provisionRestoreStep).Status = protocolstate.StepRunning
			}, protocolstate.ServerRestoring, ""},
		{"restoring until the unit starts", protocolstate.ServerRestoring, protocolstate.OperationRunning,
			func(step func(string) *store.OperationStep) {
				step(provisionRestoreStep).Status = protocolstate.StepSucceeded
			}, protocolstate.ServerRestoring, ""},
		{"failed restore", protocolstate.ServerRestoring, protocolstate.OperationFailed,
			func(step func(string) *store.OperationStep) {
				step(provisionRestoreStep).Status = protocolstate.StepFailed
			}, protocolstate.ServerFailed, ""},
		{"start before the restore", protocolstate.ServerRestoring, protocolstate.OperationRunning,
			func(step func(string) *store.OperationStep) {
				step(provisionStartUnitStep).Status = protocolstate.StepRunning
			}, "",
			"server.provision cannot start before the selected backup is restored"},
	} {
		t.Run(test.name, func(t *testing.T) {
			stored, err := p.store.GetLogicalServer(provisionTestEnv, provisionTestServer)
			if err != nil {
				t.Fatal(err)
			}
			stored.Record.LifecycleState = test.from
			operation := p.operation
			operation.Status, operation.Steps = test.status, slices.Clone(p.operation.Steps)
			if test.change != nil {
				test.change(func(id string) *store.OperationStep { return &operation.Steps[provisionStepIndex(operation, id)] })
			}
			if test.from != protocolstate.ServerDestroyed {
				stored.Record.InstanceRef = json.RawMessage(provisionTestInstance)
			}
			next, _, err := p.workflow.ProjectLifecycle(operation, stored)
			if provisionErrText(err) != test.wantErr || next.LifecycleState != test.want {
				t.Fatalf("projection = %q, %v; want %q, %q", next.LifecycleState, err, test.want, test.wantErr)
			}
		})
	}
}
