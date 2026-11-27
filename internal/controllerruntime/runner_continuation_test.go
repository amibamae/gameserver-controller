package controllerruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

// These tests drive the real runner, engine and Bolt store end to end. They
// pin that durable work makes progress while the controller keeps running:
// an operation that waits for an external effect is continued, and an
// accepted operation whose scheduling hint never reached the queue is still
// run. Neither may need a restart or a client replay.

const (
	continuationOperationType = "test.continuation"
	continuationAdapterID     = "hosting.continuation"
	continuationCapability    = "hosting.continuation.create"
	continuationExternalRef   = `{"adapter_id":"hosting.continuation","environment_id":"staging","resource_kind":"instance","external_id":"instance-1"}`
	// continuationDeadline is long enough for several durable rescans.
	continuationDeadline = 30 * time.Second
)

// continuationDefinition is a minimal non-lifecycle workflow whose
// reconciliation reports the external effect as completed.
type continuationDefinition struct {
	mu         sync.Mutex
	reconciles int
}

func (d *continuationDefinition) CheckPreconditions(context.Context, store.OperationRecord, store.OperationStep) error {
	return nil
}

func (d *continuationDefinition) Reconcile(context.Context, store.OperationRecord, store.OperationStep) (workflow.Resolution, error) {
	d.mu.Lock()
	d.reconciles++
	d.mu.Unlock()
	return workflow.Resolution{State: workflow.ResolutionCompleted, Output: json.RawMessage(continuationExternalRef),
		ExternalOperationRef: json.RawMessage(continuationExternalRef)}, nil
}

func (d *continuationDefinition) reconcileCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reconciles
}

func (d *continuationDefinition) BuildSuccessResult(context.Context, store.OperationRecord) (json.RawMessage, error) {
	return continuationResult(), nil
}

func (d *continuationDefinition) BuildFailureResult(context.Context, store.OperationRecord, store.OperationStep, json.RawMessage) (json.RawMessage, error) {
	return continuationResult(), nil
}

func continuationResult() json.RawMessage {
	return json.RawMessage(`{"outcome_summary":"completed","operation_type":"` + continuationOperationType + `","affected_resources":[],"completed_steps":[],"failed_steps":[],"warnings":[],"unresolved_conditions":[],"audit_event_ids":[],"partial":false}`)
}

// continuationHarness is a runtime with only the parts StartRunner uses: the
// durable store and an engine that runs continuationDefinition against a
// scripted in-process adapter.
type continuationHarness struct {
	runtime    *Runtime
	adapter    *fakeadapter.Scripted
	definition *continuationDefinition
	version    string
}

func newContinuationHarness(t *testing.T, reply fakeadapter.Reply) continuationHarness {
	t.Helper()
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := adapter.NewRegistry(schemas)
	if err != nil {
		t.Fatal(err)
	}
	refSchema := "urn:gameserver-controller:" + schemas.ProtocolVersion() + ":common:external-resource-ref"
	scripted := fakeadapter.New(adapter.Descriptor{AdapterID: continuationAdapterID, Category: adapter.CategoryHosting,
		DisplayName: "continuation test adapter", ImplementationVersion: "test-1", ProtocolVersions: []string{schemas.ProtocolVersion()},
		ContractVersions: []string{"1"}, RequiredPermissions: []string{}, Capabilities: []adapter.Capability{{Name: continuationCapability,
			Version: "1", Mutating: true, InputSchemaURI: refSchema, OutputSchemaURI: refSchema, RequiredPermissions: []string{}}}})
	if err := scripted.SetScript(continuationCapability, reply); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(scripted); err != nil {
		t.Fatal(err)
	}
	definition := &continuationDefinition{}
	definitions := workflow.NewDefinitions()
	if err := definitions.Register(continuationOperationType, definition); err != nil {
		t.Fatal(err)
	}
	operations, err := store.OpenBolt(filepath.Join(t.TempDir(), "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	engine, err := workflow.NewEngine(operations, registry, schemas, definitions, denyResume{}, time.Minute, 3)
	if err != nil {
		_ = operations.Close()
		t.Fatal(err)
	}
	runtime := &Runtime{Store: operations, Engine: engine}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Errorf("close runtime: %v", err)
		}
	})
	return continuationHarness{runtime: runtime, adapter: scripted, definition: definition, version: schemas.ProtocolVersion()}
}

// accept durably records one pending operation with a single adapter step,
// as acceptance does, without queueing it.
func (h continuationHarness) accept(t *testing.T, operationID string) {
	t.Helper()
	record := store.OperationRecord{OperationID: operationID, OperationType: continuationOperationType, ProtocolVersion: h.version,
		Target: store.OperationTarget{ServerID: "server-1", EnvironmentID: "staging"}, ActorID: "operator-1",
		IdempotencyKey: "sha256:" + strings.Repeat("1", 64), RequestFingerprint: "sha256:" + strings.Repeat("a", 64),
		RequestSnapshot: store.RequestSnapshot{OperationType: continuationOperationType, Parameters: json.RawMessage(`{}`)},
		Steps: []store.OperationStep{{StepID: "step-1", StepType: "hosting.instance.create", Status: protocolstate.StepPending,
			AdapterID: continuationAdapterID, CapabilityName: continuationCapability, CapabilityVersion: "1",
			Input: json.RawMessage(continuationExternalRef)}}}
	proof := store.IdempotencyProof{ActiveKeyVersion: "test-v1", Candidates: []store.IdempotencyVerifier{{KeyVersion: "test-v1",
		Digest: bytes.Repeat([]byte{1}, 32), BindingDigest: bytes.Repeat([]byte{2}, 32)}}}
	if _, _, err := h.runtime.Store.AcceptOperation(record, proof, nil); err != nil {
		t.Fatal(err)
	}
}

// awaitStatus polls the store until the operation reaches want or the
// deadline passes, and returns the last status it read.
func (h continuationHarness) awaitStatus(t *testing.T, operationID string, want protocolstate.OperationStatus) protocolstate.OperationStatus {
	t.Helper()
	deadline := time.Now().Add(continuationDeadline)
	for {
		stored, err := h.runtime.Store.GetOperation(operationID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Record.Status == want || time.Now().After(deadline) {
			return stored.Record.Status
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRunnerContinuesWaitingOperationWithoutRestartOrReplay(t *testing.T) {
	t.Parallel()
	h := newContinuationHarness(t, fakeadapter.Reply{Outcome: adapter.OutcomeAccepted, Output: json.RawMessage(continuationExternalRef),
		ExternalOperationRef: json.RawMessage(continuationExternalRef), ObservedAt: time.Now().UTC()})
	h.accept(t, "waiting-operation")
	h.runtime.StartRunner(context.Background(), nil)
	// The acceptance hint: the first run dispatches the step, which the
	// adapter accepts, and the operation then waits for the external effect.
	h.runtime.runner.submit("waiting-operation")
	if got := h.awaitStatus(t, "waiting-operation", protocolstate.OperationSucceeded); got != protocolstate.OperationSucceeded {
		t.Fatalf("waiting operation was not continued without a restart or replay: status %q, reconciliations %d", got, h.definition.reconcileCount())
	}
	if calls := len(h.adapter.Calls()); calls != 1 {
		t.Fatalf("continuation redispatched the adapter step: %d calls, want 1", calls)
	}
	if h.definition.reconcileCount() < 1 {
		t.Fatal("the waiting step completed without reconciliation")
	}
}

func TestRunnerRunsAcceptedOperationWhoseHintWasLost(t *testing.T) {
	t.Parallel()
	h := newContinuationHarness(t, fakeadapter.Reply{Outcome: adapter.OutcomeCompleted, Output: json.RawMessage(continuationExternalRef),
		ObservedAt: time.Now().UTC()})
	h.runtime.StartRunner(context.Background(), nil)
	// Accepted after startup recovery, and never queued: the same durable
	// state a dropped submit on a full queue leaves behind.
	h.accept(t, "unqueued-operation")
	if got := h.awaitStatus(t, "unqueued-operation", protocolstate.OperationSucceeded); got != protocolstate.OperationSucceeded {
		t.Fatalf("accepted operation was not run without a restart or replay: status %q", got)
	}
	if calls := len(h.adapter.Calls()); calls != 1 {
		t.Fatalf("adapter calls = %d, want 1", calls)
	}
}
