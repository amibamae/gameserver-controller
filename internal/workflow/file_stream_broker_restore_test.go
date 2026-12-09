package workflow

import (
	"io"
	"os"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestRestoreReadbackReopensExactStagedObject(t *testing.T) {
	broker := brokerR3New(t, 128)
	ctx := brokerR3Ctx(t)
	operation, expected, data := restoreReadbackFixture(t)

	transfer, err := broker.IssueRestoreReadback(ctx, operation, expected.DataSetID, expected)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transfer.Sink.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := transfer.Sink.Close(); err != nil {
		t.Fatal(err)
	}
	if err := transfer.Verify(); err != nil {
		t.Fatal(err)
	}

	// A new broker reopens the stage using only the durable attempt.
	operation.Steps[0].Status = protocolstate.StepSucceeded
	restarted := &FileServerBackupTransferBroker{
		root: broker.root, maxStagingBytes: broker.maxStagingBytes,
		transferLifetime: broker.transferLifetime, artifactLifetime: broker.artifactLifetime,
	}
	source, err := restarted.OpenRestoreReadback(ctx, operation, expected.DataSetID, expected)
	if err != nil {
		t.Fatal(err)
	}
	got, readErr := io.ReadAll(source)
	closeErr := source.Close()
	if readErr != nil || closeErr != nil || string(got) != string(data) {
		t.Fatalf("reopened bytes = %q, read error %v, close error %v", got, readErr, closeErr)
	}
	assertRestoreStageRejectsWrongProof(t, restarted, operation, expected, data)
}

func assertRestoreStageRejectsWrongProof(t *testing.T, broker *FileServerBackupTransferBroker, operation store.OperationRecord, expected ServerBackupStreamExpectation, data []byte) {
	t.Helper()
	ctx := brokerR3Ctx(t)
	step := operation.Steps[0]
	wrong := decodeObject(step.Output)
	wrongRef := asStringMap(wrong["object_ref"])
	wrongRef["version_id"] = "different-version"
	operation.Steps[0].Output = brokerR3JSON(t, wrong)
	source, err := broker.OpenRestoreReadback(ctx, operation, step.StepID, expected)
	if source != nil {
		brokerR3CloseLogged(t, source)
	}
	brokerR3WantErr(t, err, "restore readback result does not match the exact planned object, size and checksum")

	operation.Steps[0] = step
	operation.Steps[0].Attempt++
	source, err = broker.OpenRestoreReadback(ctx, operation, step.StepID, expected)
	if source != nil {
		brokerR3CloseLogged(t, source)
	}
	brokerR3WantErr(t, err, brokerR3ErrNoEvidence)

	operation.Steps[0] = step
	path, _ := brokerR3Paths(t, broker, operation.OperationID, step, expected.DataSetID)
	data[0] ^= 1
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	source, err = broker.OpenRestoreReadback(ctx, operation, step.StepID, expected)
	if source != nil {
		brokerR3CloseLogged(t, source)
	}
	brokerR3WantErr(t, err, brokerR3ErrStagedBytes)
}

func TestRestoreReadbackRefusesEnvironmentAndAttemptDrift(t *testing.T) {
	broker := brokerR3New(t, 128)
	ctx := brokerR3Ctx(t)
	operation, expected, _ := restoreReadbackFixture(t)

	step := operation.Steps[0]
	operation.Steps[0].Status = protocolstate.StepPending
	_, err := broker.IssueRestoreReadback(ctx, operation, step.StepID, expected)
	brokerR3WantErr(t, err, "running restore storage readback and exact expectation are required")

	operation.Steps[0] = step
	operation.Target.EnvironmentID = "production"
	_, err = broker.IssueRestoreReadback(ctx, operation, step.StepID, expected)
	brokerR3WantErr(t, err, "storage readback reference crosses its operation environment")
}

func restoreReadbackFixture(t *testing.T) (store.OperationRecord, ServerBackupStreamExpectation, []byte) {
	t.Helper()
	const stepID = "fetch-world"
	data := []byte("verified backup bytes")
	expected := brokerR3Expect(stepID, data, 64)
	step := brokerR3StorageStep(t, "storage.object.get", stepID, expected.SizeBytes, expected.SHA256)
	object := decodeObject([]byte(restoreR3ObjectRef))
	input := decodeObject(step.Input)
	input["object_ref"] = object
	step.Input = brokerR3JSON(t, input)
	step.Output = brokerR3JSON(t, map[string]any{
		"object_ref": object, "transfer_state": "complete", "bytes_sent": expected.SizeBytes,
		"computed_checksum": map[string]string{"algorithm": "sha256", "digest": expected.SHA256},
	})
	operation := store.OperationRecord{
		OperationID: "restore-operation", OperationType: "server.restore",
		Target: store.OperationTarget{ServerID: "reference-server", EnvironmentID: brokerR3Env},
		Steps:  []store.OperationStep{step},
	}
	return operation, expected, data
}
