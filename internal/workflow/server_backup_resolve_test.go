package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/inputbinding"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestBackupResolveStepInputTrustedEvidence(t *testing.T) {
	for _, tc := range []struct {
		step         string
		wantResolved string
		wantError    string
	}{
		{backupDataStepID("capture", "world"), `"preparation_id"`, "capture input requires an exact completed backup preparation"},
		{backupDataStepID("upload", "world"), `"expected_checksum"`, "storage upload input requires a complete bounded capture"},
		{backupDataStepID("readback", "world"), `"object_ref"`, "storage readback input requires a completed capture"},
		{backupValidateStep, `"checksum_algorithm"`, "backup validation requires a completed, evidence-bearing preparation"},
	} {
		t.Run(tc.step, func(t *testing.T) {
			f := newLegacyBackupPreconditionFixture(t, true)
			w := backupRefactorPreconditionWorkflow(f, protocolstate.ServerBackingUp)
			step := f.operation.Steps[backupStepIndex(f.operation, tc.step)]
			operation := backupRefactorOperationThrough(t, f, tc.step)
			checkBackupResolvedInput(t, w, operation, step, tc.wantResolved)
			got, err := w.ResolveStepInput(context.Background(), f.operation, step)
			if got != nil || err == nil || err.Error() != tc.wantError {
				t.Fatalf("without evidence got %s, %v; want %q", got, err, tc.wantError)
			}
		})
	}
}

func checkBackupResolvedInput(t *testing.T, w *ServerBackupWorkflow, operation store.OperationRecord, step store.OperationStep, expected string) {
	t.Helper()
	got, err := w.ResolveStepInput(context.Background(), operation, step)
	if err != nil || !strings.Contains(string(got), expected) {
		t.Fatalf("resolved %s, %v; expected field %q", got, err, expected)
	}
}

func TestBackupBoundResolveUsesImmutableInputBindings(t *testing.T) {
	f := newBackupR3Fixture(t, false)
	operation := backupR3Copy(f.complete)
	index := backupStepIndex(operation, backupR3Capture)
	step := operation.Steps[index]
	if len(step.InputBindings) == 0 {
		step.InputBindings = []inputbinding.Binding{{SourceStepID: backupPrepareStep, SourcePointer: "/preparation_id", TargetPointer: "/preparation_id"}}
		operation.Steps[index] = step
	}
	w := f.backupR3Workflow(f.server, backupR3Streams{})
	resolved, err := w.ResolveStepInput(context.Background(), operation, step)
	if err != nil || stringValueMap(decodeObject(resolved), "preparation_id") != "preparation-1" {
		t.Fatalf("bound capture was not resolved from complete prepare evidence: %s, %v", resolved, err)
	}
	step.StepID = "outside"
	resolved, err = w.ResolveStepInput(context.Background(), operation, step)
	if resolved != nil || backupR3ErrText(err) != `bound backup step "outside" is not part of the accepted plan` {
		t.Fatalf("resolution outside the accepted plan = %s, %v", resolved, err)
	}
}

func TestBackupBoundValidationStreamsUseAcceptedDataSetOrder(t *testing.T) {
	f := newBackupR3Fixture(t, false)
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, *store.OperationRecord)
		want   string
	}{
		{name: "strict wire shape in accepted order"},
		{name: "both lists reordered", mutate: reorderBackupValidationStreams,
			want: `validation object and stream for data set "nether" do not match the exact uploaded object`},
		{name: "manifest version changed", mutate: backupValidationValue("objects", "version_id", "other"),
			want: `validation object and stream for data set "nether" do not match the exact uploaded object`},
		{name: "stream version omitted", mutate: backupValidationValue("object_streams", "version_id", nil),
			want: `validation object and stream for data set "nether" do not match the exact uploaded object`},
		{name: "manifest length differs from accepted data sets", mutate: shortenBackupValidationManifest,
			want: "validation object and stream lists do not cover the accepted data sets"},
		{name: "stream length differs from accepted data sets", mutate: shortenBackupValidationStreams,
			want: "validation object and stream lists do not cover the accepted data sets"},
		{name: "manifest digest differs from capture", mutate: backupValidationValue("objects", "checksum", backupTestDigest),
			want: `validation manifest size or checksum for data set "nether" does not match the exact capture`},
		{name: "manifest size differs from capture", mutate: backupValidationValue("objects", "size_bytes", 8),
			want: `validation manifest size or checksum for data set "nether" does not match the exact capture`},
		{name: "recorded upload is incomplete", mutate: backupValidationPending("upload"),
			want: `validation data set "nether" has no exact completed upload`},
		{name: "recorded capture is incomplete", mutate: backupValidationPending("capture"),
			want: `validation data set "nether" has no exact completed capture`},
		{name: "duplicate accepted IDs", mutate: backupValidationDuplicateIDs,
			want: "validation object and stream lists do not cover the accepted data sets"},
	} {
		t.Run(test.name, func(t *testing.T) {
			operation := newBoundBackupValidationOperation(t, f)
			if test.mutate != nil {
				test.mutate(t, &operation)
			}
			checkBoundBackupValidationStreams(t, f, operation, test.want)
		})
	}
}

func checkBoundBackupValidationStreams(t *testing.T, f backupR3Fixture, operation store.OperationRecord, want string) {
	t.Helper()
	step := operationStep(operation, backupValidateStep)
	schema := "urn:gameserver-controller:" + operation.ProtocolVersion + ":game:backup-validate-input"
	if err := f.workflow.schemas.ValidateJSON(schema, step.ResolvedInput); err != nil {
		t.Fatalf("fixture must carry the exact schema-valid adapter input: %v", err)
	}
	issued := false
	broker := backupR3Streams{issue: func(_ store.OperationStep, expectations []ServerBackupStreamExpectation, direction string) ([]adapter.StreamTransfer, error) {
		issued = true
		checkBoundBackupExpectations(t, expectations, direction)
		return backupR3Transfers(expectations, direction), nil
	}}
	deadline := time.Now().Add(time.Minute)
	transfers, err := f.backupR3Workflow(f.server, broker).StreamTransfersForStep(context.Background(), operation, step, deadline)
	if want != "" {
		if backupR3ErrText(err) != want || issued {
			t.Fatalf("unsafe validation returned %v (issued %t), want %q before broker", err, issued, want)
		}
		return
	}
	if err != nil || !issued || len(transfers) != 2 {
		t.Fatalf("bound validation returned %d transfers, issued %t, error %v", len(transfers), issued, err)
	}
}

func checkBoundBackupExpectations(t *testing.T, expectations []ServerBackupStreamExpectation, direction string) {
	t.Helper()
	want := []ServerBackupStreamExpectation{
		{DataSetID: "nether", SizeBytes: 7, MaximumBytes: 7, SHA256: backupR3OtherDigest},
		{DataSetID: "world", SizeBytes: 32, MaximumBytes: 32, SHA256: backupTestDigest},
	}
	if direction != "controller_to_adapter" || !slices.Equal(expectations, want) {
		t.Fatalf("broker received %s %+v, want controller_to_adapter %+v", direction, expectations, want)
	}
}

func newBoundBackupValidationOperation(t *testing.T, f backupR3Fixture) store.OperationRecord {
	t.Helper()
	operation := backupR3Copy(f.complete)
	ids := []string{"nether", "world"}
	prepare := operationStep(operation, backupPrepareStep)
	input := decodeObject(prepare.Input)
	input["data_set_ids"] = ids
	backupR3SetStep(&operation, backupPrepareStep, func(step *store.OperationStep) {
		step.Input = backupJSON(t, input)
	})
	setBackupOutputField(t, &operation, backupPrepareStep, "data_set_ids", ids)

	capture := boundBackupNetherCapture(t, operationStep(operation, backupR3Capture), operation.OperationID)
	put := boundBackupNetherUpload(t, operationStep(operation, backupR3Upload), operation.OperationID, operation.Target.ServerID)
	validationIndex := backupStepIndex(operation, backupValidateStep)
	operation.Steps = slices.Insert(operation.Steps, validationIndex, capture, put)
	step := operationStep(operation, backupValidateStep)
	step.InputBindings = []inputbinding.Binding{{SourceStepID: backupPrepareStep, SourcePointer: "/consistency_evidence", TargetPointer: "/manifest/consistency/evidence"}}
	step.ResolvedInput = boundBackupValidationPayload(t, operation, step)
	operation.Steps[backupStepIndex(operation, backupValidateStep)] = step
	return operation
}

func boundBackupNetherCapture(t *testing.T, capture store.OperationStep, backupID string) store.OperationStep {
	t.Helper()
	capture.StepID = backupDataStepID("capture", "nether")
	input := decodeObject(effectiveStepInput(capture))
	input["data_set_id"] = "nether"
	input["capture_id"] = backupCaptureID(backupID, "nether")
	capture.ResolvedInput = backupJSON(t, input)
	output := decodeObject(capture.Output)
	output["data_set_id"] = input["data_set_id"]
	output["capture_id"] = input["capture_id"]
	output["size_bytes"] = 7
	output["checksum"] = map[string]any{"algorithm": "sha256", "digest": backupR3OtherDigest}
	capture.Output = backupJSON(t, output)
	return capture
}

func boundBackupNetherUpload(t *testing.T, put store.OperationStep, backupID, serverID string) store.OperationStep {
	t.Helper()
	put.StepID = backupDataStepID("upload", "nether")
	input := decodeObject(effectiveStepInput(put))
	target := asStringMap(input["target"])
	target["key"] = backupObjectKey(serverID, backupID, "nether")
	put.ResolvedInput = backupJSON(t, input)
	output := decodeObject(put.Output)
	object := asStringMap(output["object_ref"])
	object["key"], object["version_id"] = target["key"], "nether-v1"
	output["target"], output["bytes_received"] = target, 7
	put.Output = backupJSON(t, output)
	return put
}

func boundBackupValidationPayload(t *testing.T, operation store.OperationRecord, step store.OperationStep) json.RawMessage {
	t.Helper()
	nether := stepField(operationStep(operation, backupDataStepID("upload", "nether")).Output, "object_ref")
	world := stepField(operationStep(operation, backupR3Upload).Output, "object_ref")
	input := decodeObject(effectiveStepInput(step))
	manifest := asStringMap(input["manifest"])
	manifest["objects"] = []any{
		map[string]any{"object_ref": nether, "size_bytes": 7, "checksum_algorithm": "sha256", "checksum": backupR3OtherDigest},
		map[string]any{"object_ref": world, "size_bytes": 32, "checksum_algorithm": "sha256", "checksum": backupTestDigest},
	}
	input["object_streams"] = []any{map[string]any{"object_ref": nether}, map[string]any{"object_ref": world}}
	return backupJSON(t, input)
}

func reorderBackupValidationStreams(t *testing.T, operation *store.OperationRecord) {
	t.Helper()
	mutateBoundBackupValidation(t, operation, func(input map[string]any) {
		objects := asAnySlice(asStringMap(input["manifest"])["objects"])
		objects[0], objects[1] = objects[1], objects[0]
		streams := asAnySlice(input["object_streams"])
		streams[0], streams[1] = streams[1], streams[0]
	})
}

func shortenBackupValidationManifest(t *testing.T, operation *store.OperationRecord) {
	t.Helper()
	mutateBoundBackupValidation(t, operation, func(input map[string]any) {
		manifest := asStringMap(input["manifest"])
		manifest["objects"] = asAnySlice(manifest["objects"])[:1]
	})
}

func shortenBackupValidationStreams(t *testing.T, operation *store.OperationRecord) {
	t.Helper()
	mutateBoundBackupValidation(t, operation, func(input map[string]any) {
		input["object_streams"] = asAnySlice(input["object_streams"])[:1]
	})
}

func backupValidationValue(list, key string, value any) func(*testing.T, *store.OperationRecord) {
	return func(t *testing.T, operation *store.OperationRecord) {
		t.Helper()
		mutateBoundBackupValidation(t, operation, func(input map[string]any) {
			items := asAnySlice(input[list])
			if list == "objects" {
				items = asAnySlice(asStringMap(input["manifest"])[list])
			}
			target := asStringMap(items[0])
			if key == "version_id" {
				target = asStringMap(target["object_ref"])
			}
			if value == nil {
				delete(target, key)
			} else {
				target[key] = value
			}
		})
	}
}

func mutateBoundBackupValidation(t *testing.T, operation *store.OperationRecord, change func(map[string]any)) {
	t.Helper()
	backupR3SetStep(operation, backupValidateStep, func(step *store.OperationStep) {
		input := decodeObject(step.ResolvedInput)
		change(input)
		step.ResolvedInput = backupJSON(t, input)
	})
}

func backupValidationPending(action string) func(*testing.T, *store.OperationRecord) {
	return func(t *testing.T, operation *store.OperationRecord) {
		t.Helper()
		backupR3Pending(operation, backupDataStepID(action, "nether"))
	}
}

func backupValidationDuplicateIDs(t *testing.T, operation *store.OperationRecord) {
	t.Helper()
	backupR3SetStep(operation, backupPrepareStep, func(step *store.OperationStep) {
		input := decodeObject(step.Input)
		input["data_set_ids"] = []string{"world", "world"}
		step.Input = backupJSON(t, input)
	})
}
