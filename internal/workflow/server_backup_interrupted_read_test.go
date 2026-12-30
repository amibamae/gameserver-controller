package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// These tests stop the controller normally, by ending its run, in the middle
// of one backup step, and start it again on the same files.

// stoppedCall is what happens to the adapter call during which the run ends.
type stoppedCall func(next adapterRuntime, stop func(), call adapterCall) (adapter.InvokeResponse, error)

type adapterCall struct {
	ctx       context.Context
	adapterID string
	request   adapter.InvokeRequest
}

func (c adapterCall) send(next adapterRuntime) (adapter.InvokeResponse, error) {
	return next.Invoke(c.ctx, c.adapterID, c.request)
}

// stopBeforeCall ends the run before the adapter gets the call.
func stopBeforeCall(next adapterRuntime, stop func(), call adapterCall) (adapter.InvokeResponse, error) {
	stop()
	return call.send(next)
}

// stopBeforeReply lets the adapter finish and ends the run before its reply
// arrives, which the registry reports as uncertain for a call that changes
// something.
func stopBeforeReply(next adapterRuntime, stop func(), call adapterCall) (adapter.InvokeResponse, error) {
	if _, err := call.send(next); err != nil {
		return adapter.InvokeResponse{}, err
	}
	stop()
	return adapter.InvokeResponse{}, &adapter.InvocationError{MayHaveSideEffects: backupStepMayMutate(call.request.Params.Capability), Cause: call.ctx.Err()}
}

// stoppingAdapters ends the run in the call of one step.
type stoppingAdapters struct {
	adapterRuntime
	step string
	call stoppedCall
	stop func()
}

func (s stoppingAdapters) Invoke(ctx context.Context, adapterID string, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	call := adapterCall{ctx, adapterID, request}
	if request.Params.RequestContext.StepID != s.step {
		return call.send(s.adapterRuntime)
	}
	return s.call(s.adapterRuntime, s.stop, call)
}

// stopped runs the backup until the controller is stopped in step, and
// returns what it left in the store.
func (f *crashedBackup) stopped(t *testing.T, step string, call stoppedCall) store.OperationRecord {
	t.Helper()
	ctx, stop := context.WithCancel(f.ctx)
	defer stop()
	f.engine.adapters = stoppingAdapters{f.replies, step, call, stop}
	if _, err := f.engine.Run(ctx, resumedBackupID); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatalf("the backup ended without a call of %s", step)
	}
	left, err := f.durable.GetOperation(resumedBackupID)
	if err != nil {
		t.Fatal(err)
	}
	return left.Record
}

// lockOwner is the operation that holds the server lock, or "".
func (f *crashedBackup) lockOwner(t *testing.T) string {
	t.Helper()
	lock, err := f.durable.GetResourceLock(store.LogicalServerLockScope(startTestEnvID, startTestServerID))
	if errors.Is(err, store.ErrNotFound) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return lock.OperationID
}

// stoppedState is what a stop in one step leaves behind.
type stoppedState struct {
	operation  protocolstate.OperationStatus
	step       protocolstate.StepStatus
	attempt    int
	server     protocolstate.ServerState
	generation string
	lock       string
}

func (f *crashedBackup) checkStopped(t *testing.T, left store.OperationRecord, stepID string, want stoppedState) {
	t.Helper()
	step, server := operationStep(left, stepID), f.server(t)
	got := stoppedState{left.Status, step.Status, step.Attempt, server.LifecycleState, server.DataGenerationStatus, f.lockOwner(t)}
	if got != want {
		t.Fatalf("stopped in %s:\n got %+v\nwant %+v\nerror %s", stepID, got, want, left.Error)
	}
}

// keptRead is a read-only step, the server state in which it runs, and the
// state that a failure of the step leaves behind.
type keptRead struct {
	step       string
	server     protocolstate.ServerState
	generation string
	down       protocolstate.ServerState
	after      string
}

// left is the state after a stop in the step: the read is still running and
// the backup still has the server.
func (r keptRead) left() stoppedState {
	return stoppedState{protocolstate.OperationRunning, protocolstate.StepRunning, 1, r.server, r.generation, resumedBackupID}
}

// failed is the state after the step failed in the given attempt, which
// releases the server.
func (r keptRead) failed(attempt int) stoppedState {
	return stoppedState{protocolstate.OperationFailed, protocolstate.StepFailed, attempt, r.down, r.after, ""}
}

// readsBeforeStart are the reads of every backup of a running server.
var readsBeforeStart = []keptRead{
	{backupInspectInstanceStep, protocolstate.ServerReady, "known", protocolstate.ServerReady, "known"},
	{backupInspectRuntimeStep, protocolstate.ServerReady, "known", protocolstate.ServerReady, "known"},
	{backupDescribeDataStep, protocolstate.ServerReady, "known", protocolstate.ServerReady, "known"},
	{backupDataStepID("readback", "world"), protocolstate.ServerBackingUp, "known", protocolstate.ServerStopped, "known"},
	{backupValidateStep, protocolstate.ServerBackingUp, "known", protocolstate.ServerStopped, "known"},
}

type keptReadPlan struct {
	name   string
	resume bool
	reads  []keptRead
	server protocolstate.ServerState
}

var keptReadPlans = []keptReadPlan{
	{"resuming", true, append(slices.Clone(readsBeforeStart),
		keptRead{backupVerifyRuntimeStep, protocolstate.ServerStarting, "unknown", protocolstate.ServerFailed, "unknown"},
		keptRead{backupReadinessStep, protocolstate.ServerValidating, "unknown", protocolstate.ServerDegraded, "known"}), protocolstate.ServerReady},
	{"stopped", false, append(slices.Clone(readsBeforeStart),
		keptRead{backupVerifyStoppedStep, protocolstate.ServerBackingUp, "known", protocolstate.ServerFailed, "unknown"}), protocolstate.ServerStopped},
}

// eachKeptRead runs check for every read-only step of both backup plans.
func eachKeptRead(t *testing.T, check func(*testing.T, keptReadPlan, keptRead)) {
	t.Helper()
	for _, plan := range keptReadPlans {
		for _, read := range plan.reads {
			t.Run(plan.name+"/"+read.step, func(t *testing.T) { check(t, plan, read) })
		}
	}
}

// TestBackupKeepsAReadThatAControllerStopCutShort pins that a normal stop
// leaves a read as a crash does, and that the restarted controller repeats
// only that read.
func TestBackupKeepsAReadThatAControllerStopCutShort(t *testing.T) {
	for name, call := range map[string]stoppedCall{"before the call": stopBeforeCall, "before the reply": stopBeforeReply} {
		eachKeptRead(t, func(t *testing.T, plan keptReadPlan, read keptRead) {
			t.Run(name, func(t *testing.T) {
				f := newCrashedBackup(t, plan.resume)
				left := f.stopped(t, read.step, call)
				f.checkStopped(t, left, read.step, read.left())
				if len(left.Error) != 0 || len(operationStep(left, read.step).Error) != 0 {
					t.Errorf("the stop recorded an error: %s %s", left.Error, operationStep(left, read.step).Error)
				}
				f.restart(t)
				finished := f.run(t)
				f.checkOnlyRepeat(t, finished, read.step)
				f.checkStopped(t, finished, read.step, stoppedState{protocolstate.OperationSucceeded, protocolstate.StepSucceeded, 2, plan.server, "known", ""})
				if plan.resume {
					f.checkProvenRuntime(t)
				}
			})
		})
	}
}

// checkOnlyRepeat requires every step but the stopped one to have run once.
func (f *crashedBackup) checkOnlyRepeat(t *testing.T, finished store.OperationRecord, stopped string) {
	t.Helper()
	for _, step := range finished.Steps {
		if step.StepID != stopped && step.Attempt != 1 {
			t.Errorf("%s ran %d times; only %s was stopped", step.StepID, step.Attempt, stopped)
		}
	}
}

// cutStream moves the first bytes of a step's one stream, ends the run and
// keeps the adapter's end of the stream.
type cutStream struct {
	bytes int
	sink  io.Writer
	read  io.Reader
}

func (c *cutStream) call(_ adapterRuntime, stop func(), call adapterCall) (adapter.InvokeResponse, error) {
	streams := call.request.Params.RequestContext
	id := streams.StreamTransfers[0].TransferID
	var err error
	if backupEngineStreamDirections[call.request.Params.Capability] == "adapter_to_controller" {
		sink, openErr := streams.CreateStream(id)
		c.sink = sink
		_, err = io.WriteString(sink, backupEngineWorld[:c.bytes])
		err = errors.Join(openErr, err)
	} else {
		source, openErr := streams.OpenStream(id)
		c.read = source
		_, err = io.CopyN(io.Discard, source, int64(c.bytes))
		err = errors.Join(openErr, err)
	}
	if err != nil {
		return adapter.InvokeResponse{}, err
	}
	stop()
	return adapter.InvokeResponse{}, &adapter.InvocationError{Cause: errors.New("streamed adapter invocation failed")}
}

// use tries to move another byte through the end that the adapter still has.
func (c *cutStream) use() error {
	if c.sink != nil {
		_, err := c.sink.Write([]byte{0})
		return err
	}
	_, err := c.read.Read(make([]byte, 1))
	return err
}

// stagedAttempt reads what an attempt of a stream step left in staging.
func (f *crashedBackup) stagedAttempt(t *testing.T, step string, attempt int) (stagedStreamRecord, []byte, error) {
	t.Helper()
	dataPath, metaPath, err := f.definition.transfers.(*FileServerBackupTransferBroker).streamPaths(resumedBackupID, step, attempt, "world")
	if err != nil {
		t.Fatal(err)
	}
	record, err := readStagedStreamRecord(metaPath)
	if err != nil {
		return record, nil, err
	}
	data, err := os.ReadFile(dataPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return record, data, nil
}

// TestStoppedBackupStreamNeverCountsAsVerified stops the controller in the
// middle of a stream. Its end is closed, its bytes are not accepted as
// evidence, and the repeat moves and measures all bytes again.
func TestStoppedBackupStreamNeverCountsAsVerified(t *testing.T) {
	readback := backupDataStepID("readback", "world")
	for _, step := range []string{readback, backupValidateStep} {
		t.Run(step, func(t *testing.T) {
			f := newCrashedBackup(t, true)
			cut := &cutStream{bytes: len(backupEngineWorld) / 2}
			left := f.stopped(t, step, cut.call)
			if err := cut.use(); !errors.Is(err, os.ErrClosed) {
				t.Errorf("the adapter's end after the stop = %v, want it closed", err)
			}
			f.checkStreamRecord(t, step, 1, backupEngineWorld[:cut.bytes])
			f.checkRefusedAsEvidence(t, left, step)

			f.restart(t)
			finished := f.run(t)
			f.check(t, step, crashedBackupOutcome{protocolstate.OperationSucceeded, protocolstate.ServerReady, 2})
			f.checkStreamRecord(t, step, 2, backupEngineWorld)
			f.checkOnlyRepeat(t, finished, step)
			if step == readback {
				f.checkOnlyRepeatStaged(t, step)
			}
		})
	}
}

// checkStreamRecord requires the attempt to have measured exactly the moved
// bytes, and to count as complete only when they are all of the world.
func (f *crashedBackup) checkStreamRecord(t *testing.T, step string, attempt int, moved string) {
	t.Helper()
	record, _, err := f.stagedAttempt(t, step, attempt)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(moved))
	if record.ActualSize != int64(len(moved)) || record.ActualSHA256 != hex.EncodeToString(digest[:]) {
		t.Errorf("attempt %d measured %d bytes with digest %s, want %d", attempt, record.ActualSize, record.ActualSHA256, len(moved))
	}
	if whole := moved == backupEngineWorld; record.Complete != whole {
		t.Errorf("attempt %d complete = %t, want %t", attempt, record.Complete, whole)
	}
}

// checkOnlyRepeatStaged requires the repeated readback to have staged all
// bytes and the stopped one to be gone.
func (f *crashedBackup) checkOnlyRepeatStaged(t *testing.T, step string) {
	t.Helper()
	if _, data, err := f.stagedAttempt(t, step, 2); err != nil || string(data) != backupEngineWorld {
		t.Errorf("repeated readback staged %q, %v", data, err)
	}
	if _, _, err := f.stagedAttempt(t, step, 1); err == nil {
		t.Error("the stopped readback is still staged")
	}
}

// checkRefusedAsEvidence requires the broker to refuse the stopped attempt
// even if the step were recorded as succeeded.
func (f *crashedBackup) checkRefusedAsEvidence(t *testing.T, left store.OperationRecord, stepID string) {
	t.Helper()
	claimed := operationStep(left, stepID)
	claimed.Status = protocolstate.StepSucceeded
	size := int64(len(backupEngineWorld))
	expected := []ServerBackupStreamExpectation{{DataSetID: "world", SizeBytes: size, MaximumBytes: size, SHA256: backupEngineChecksum()["digest"].(string)}}
	err := f.definition.transfers.VerifyStepStreams(f.ctx, left, claimed, expected)
	const want = "stream completion evidence does not match the exact operation, step, data set, size, and checksum"
	if err == nil || err.Error() != want {
		t.Errorf("verify the stopped stream = %v, want %s", err, want)
	}
}

// TestBackupFailsAStoppedReadWithoutAnAttemptLeft pins that a read that the
// next run could not repeat fails at once and releases the server. Kept, it
// would hold the backup and the server for an operator.
func TestBackupFailsAStoppedReadWithoutAnAttemptLeft(t *testing.T) {
	eachKeptRead(t, func(t *testing.T, plan keptReadPlan, read keptRead) {
		f := newCrashedBackup(t, plan.resume)
		f.engine.maxStepAttempts = 1
		f.checkStopped(t, f.stopped(t, read.step, stopBeforeCall), read.step, read.failed(1))
	})
	t.Run("second stop", func(t *testing.T) {
		read := readsBeforeStart[1]
		for limit, want := range map[int]stoppedState{
			2: read.failed(2),
			3: {protocolstate.OperationRunning, protocolstate.StepRunning, 2, read.server, read.generation, resumedBackupID},
		} {
			f := newCrashedBackup(t, true)
			f.stopped(t, read.step, stopBeforeCall)
			f.restart(t)
			f.engine.maxStepAttempts = limit
			f.checkStopped(t, f.stopped(t, read.step, stopBeforeCall), read.step, want)
		}
	})
}

// expireOperation moves the stored deadline of the backup into the past, as if
// the controller had been down until then.
func (f *crashedBackup) expireOperation(t *testing.T) {
	t.Helper()
	if err := f.durable.Close(); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Minute)
	editStoredOperation(t, f.path, resumedBackupID, func(record *store.OperationRecord) { record.Deadline = &past })
}

// editStoredOperation changes a stored operation in the closed database at path.
func editStoredOperation(t *testing.T, path, id string, edit func(*store.OperationRecord)) {
	t.Helper()
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		operations := tx.Bucket([]byte("operations"))
		var stored struct {
			Revision json.RawMessage       `json:"revision"`
			Record   store.OperationRecord `json:"record"`
		}
		if err := json.Unmarshal(operations.Get([]byte(id)), &stored); err != nil {
			return err
		}
		edit(&stored.Record)
		encoded, err := json.Marshal(stored)
		if err != nil {
			return err
		}
		return operations.Put([]byte(id), encoded)
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
}

// TestKeptReadStillEndsAtTheOperationDeadline pins that keeping a read does
// not extend the operation: once its deadline has passed, the restarted
// controller fails it where the stop would have, and releases the server.
func TestKeptReadStillEndsAtTheOperationDeadline(t *testing.T) {
	eachKeptRead(t, func(t *testing.T, plan keptReadPlan, read keptRead) {
		f := newCrashedBackup(t, plan.resume)
		f.stopped(t, read.step, stopBeforeCall)
		f.expireOperation(t)
		f.restart(t)
		expired := f.run(t)
		f.checkStopped(t, expired, read.step, read.failed(2))
		if code := errorCode(expired.Error); code != "core.operation.deadline_exceeded" {
			t.Errorf("failure code = %s", code)
		}
	})
}

// TestKeptReadAfterItsStagingExpired pins what a controller finds that was
// down for longer than staged bytes are kept. The backup never succeeds, and
// always releases its server.
func TestKeptReadAfterItsStagingExpired(t *testing.T) {
	refused := stoppedState{protocolstate.OperationFailed, protocolstate.StepFailed, 1, protocolstate.ServerStopped, "known", ""}
	failed := func(server protocolstate.ServerState) stoppedState {
		return stoppedState{protocolstate.OperationFailed, protocolstate.StepSucceeded, 2, server, "known", ""}
	}
	wants := map[string]stoppedState{
		backupDataStepID("readback", "world"): refused,
		backupValidateStep:                    refused,
		backupVerifyRuntimeStep:               failed(protocolstate.ServerDegraded),
		backupReadinessStep:                   failed(protocolstate.ServerDegraded),
		backupVerifyStoppedStep:               failed(protocolstate.ServerStopped),
	}
	eachKeptRead(t, func(t *testing.T, plan keptReadPlan, read keptRead) {
		want, staged := wants[read.step]
		if !staged {
			t.Skip("nothing is staged before the capture")
		}
		f := newCrashedBackup(t, plan.resume)
		f.stopped(t, read.step, stopBeforeCall)
		f.restart(t)
		f.definition.transfers.(*FileServerBackupTransferBroker).artifactLifetime = time.Nanosecond
		f.checkStopped(t, f.run(t), read.step, want)
	})
}

// stoppingTransfers ends the run when a step asks for its streams, after the
// step was claimed and before its adapter is called.
type stoppingTransfers struct {
	ServerBackupTransferBroker
	step string
	stop func()
}

func (s stoppingTransfers) IssueStepStreamTransfers(ctx context.Context, operation store.OperationRecord, step store.OperationStep, expectations []ServerBackupStreamExpectation, direction string) ([]adapter.StreamTransfer, error) {
	if step.StepID == s.step {
		s.stop()
	}
	return s.ServerBackupTransferBroker.IssueStepStreamTransfers(ctx, operation, step, expectations, direction)
}

// TestBackupStoppedWhileAStepsStreamsAreIssued pins the moment between the
// claim and the call: a read is kept, and an upload fails as before.
func TestBackupStoppedWhileAStepsStreamsAreIssued(t *testing.T) {
	uploadFailed := stoppedState{protocolstate.OperationFailed, protocolstate.StepFailed, 1, protocolstate.ServerStopped, "known", ""}
	for step, want := range map[string]stoppedState{
		readsBeforeStart[3].step:            readsBeforeStart[3].left(),
		readsBeforeStart[4].step:            readsBeforeStart[4].left(),
		backupDataStepID("upload", "world"): uploadFailed,
	} {
		t.Run(step, func(t *testing.T) {
			f := newCrashedBackup(t, true)
			ctx, stop := context.WithCancel(f.ctx)
			defer stop()
			broker := f.definition.transfers
			f.definition.transfers = stoppingTransfers{broker, step, stop}
			left, err := f.engine.Run(ctx, resumedBackupID)
			f.checkStopped(t, left.Record, step, want)
			if want == uploadFailed {
				if code := errorCode(left.Record.Error); err != nil || code != "core.workflow.stream_transfer_failed" {
					t.Errorf("upload ended with %v, code %s", err, code)
				}
				return
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("run error = %v, want the cancellation", err)
			}
			f.definition.transfers = broker
			f.restart(t)
			f.run(t)
			f.check(t, step, crashedBackupOutcome{protocolstate.OperationSucceeded, protocolstate.ServerReady, 2})
		})
	}
}
