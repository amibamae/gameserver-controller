package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/adapterprocess"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const referenceReadinessOverrideFile = "start-readiness-override.json"

type referenceReadinessOverride struct {
	RuntimeID   string        `json:"runtime_id,omitempty"`
	Age         time.Duration `json:"age,omitempty"`
	CheckResult string        `json:"check_result,omitempty"`
}

// All three replies satisfy the output schema. The normally built controller
// must still enforce exact, current and passing evidence before projecting Ready.
func TestReferenceControllerRejectsUnusableStartReadiness(t *testing.T) {
	cases := []struct {
		name     string
		override referenceReadinessOverride
	}{
		{"previous runtime", referenceReadinessOverride{RuntimeID: "unit-incarnation-1"}},
		{"stale observation", referenceReadinessOverride{Age: 10 * time.Minute}},
		{"unknown required check", referenceReadinessOverride{CheckResult: "unknown"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := prepareReferenceFixture(t)
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			controller := openReferenceReadinessController(t, f)
			cleanupReferenceController(t, controller)
			controller.StartRunner(ctx, nil)
			runReferenceOperation(t, ctx, controller, "server.define", referenceDefinition())
			ready := runReferenceOperation(t, ctx, controller, "server.provision", referenceProvisionRequest())
			assertReferenceReady(t, controller, ready)
			stop := runReferenceOperation(t, ctx, controller, "server.stop", referenceDocument{"drain": false})
			assertReferenceResult(t, controller, stop, protocolstate.ServerStopped)

			if err := referenceWriteJSON(filepath.Join(f.dir, referenceReadinessOverrideFile), tc.override); err != nil {
				t.Fatal(err)
			}
			failed := runReferenceStartToFailure(t, ctx, controller)
			assertReferenceDegradedStart(t, controller, failed)
			assertReferenceLifecycleCalls(t, f.dir)
		})
	}
}

func openReferenceReadinessController(t *testing.T, f referenceFixture) *Runtime {
	t.Helper()
	original := f.configText(t, false)
	game := f.processAdapterYAML(t, referenceGame, "game", false)
	override := strings.Replace(game, "TestHelperReferenceAdapter", "TestHelperReferenceStartReadinessAdapter", 1)
	configured := strings.Replace(original, game, override, 1)
	if configured == original {
		t.Fatal("could not select the scripted readiness adapter")
	}
	return f.openConfig(t, configured)
}

func runReferenceStartToFailure(t *testing.T, ctx context.Context, r *Runtime) store.OperationRecord {
	t.Helper()
	request := referenceDocument{"expected_instance_ref": referenceInstance()}
	accepted, replayed, err := acceptReferenceOperation(t, ctx, r, "server.start", request)
	if err != nil || replayed {
		t.Fatalf("accept server.start = replayed %v, %v", replayed, err)
	}
	return waitReferenceOperationState(t, ctx, r, accepted.Record.OperationID, protocolstate.OperationFailed)
}

func assertReferenceDegradedStart(t *testing.T, r *Runtime, failed store.OperationRecord) {
	t.Helper()
	assertReferenceStepStatus(t, failed, "check-readiness", protocolstate.StepSucceeded)
	if runtimeID := referenceRuntimeValue(t, failed, "verify-runtime"); runtimeID != "unit-incarnation-2" {
		t.Fatalf("verified unit runtime %q, want unit-incarnation-2", runtimeID)
	}
	assertReferenceProblem(t, failed.Error, referenceDocument{
		"code": "core.workflow.postcondition_unmet", "category": "safety_blocked",
		"message":      "Completed adapter steps did not satisfy the operation's required postconditions.",
		"operation_id": failed.OperationID, "retryable": false,
		"recovery": referenceDocument{"action": "inspect_operation", "operator_required": false},
	})
	assertReferenceFailedStartResult(t, failed)
	server, err := r.Store.GetLogicalServer(referenceEnvironment, referenceServer)
	if err != nil {
		t.Fatal(err)
	}
	if server.Record.LifecycleState != protocolstate.ServerDegraded || server.Record.DesiredState != "running" {
		t.Fatalf("unsuccessful readiness projected state %s and desired state %q, want degraded/running", server.Record.LifecycleState, server.Record.DesiredState)
	}
}

func assertReferenceFailedStartResult(t *testing.T, failed store.OperationRecord) {
	t.Helper()
	var result struct {
		Partial       bool            `json:"partial"`
		OperationData json.RawMessage `json:"operation_data"`
	}
	if err := json.Unmarshal(failed.Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.Partial || len(result.OperationData) != 0 {
		t.Fatalf("failed start needs a partial result without readiness data, got %s", failed.Result)
	}
}

type referenceStartReadinessAdapter struct {
	*referenceProvider
}

func (p referenceStartReadinessAdapter) Invoke(ctx context.Context, req adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	reply, err := p.referenceProvider.Invoke(ctx, req)
	if err != nil || req.Params.Capability != "game.readiness.check" {
		return reply, err
	}
	var override referenceReadinessOverride
	err = referenceReadJSON(filepath.Join(p.directory, referenceReadinessOverrideFile), &override)
	if errors.Is(err, os.ErrNotExist) {
		return reply, nil
	}
	if err != nil {
		return adapter.InvokeResponse{}, err
	}
	reply.Result.Output, err = override.apply(reply.Result.Output, reply.Result.ObservedAt)
	return reply, err
}

func (o referenceReadinessOverride) apply(raw json.RawMessage, observed time.Time) (json.RawMessage, error) {
	var output referenceDocument
	if err := json.Unmarshal(raw, &output); err != nil {
		return nil, err
	}
	if o.RuntimeID != "" {
		output["runtime_id"] = o.RuntimeID
	}
	if o.Age > 0 {
		output["observed_at"] = observed.Add(-o.Age).Format(time.RFC3339Nano)
	}
	checks, ok := output["check_results"].([]any)
	if !ok || len(checks) != 1 {
		return nil, errors.New("expected exactly one scripted readiness check")
	}
	check, ok := checks[0].(map[string]any)
	if !ok {
		return nil, errors.New("expected a scripted readiness check object")
	}
	if o.Age > 0 {
		check["observed_at"] = output["observed_at"]
	}
	if o.CheckResult != "" {
		check["result"] = o.CheckResult
	}
	return json.Marshal(output)
}

func TestHelperReferenceStartReadinessAdapter(t *testing.T) {
	if os.Getenv(referenceAdapterEnv) != referenceGame {
		return
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	provider := referenceStartReadinessAdapter{&referenceProvider{
		Scripted:  fakeadapter.New(referenceDescriptor(referenceGame, schemas.ProtocolVersion())),
		directory: os.Getenv(referenceDirectoryEnv),
	}}
	err = adapterprocess.Serve(context.Background(), provider, os.Stdin, os.Stdout, adapterprocess.ServeOptions{Schemas: schemas, EnableLocalStreams: true})
	if err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}
