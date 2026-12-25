package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// engineInterruptedReadDefinition opts in to keeping an interrupted read when
// retry is true.
type engineInterruptedReadDefinition struct {
	*testDefinition
	retry bool
}

func (d engineInterruptedReadDefinition) RetryInterruptedRead(store.OperationRecord, store.OperationStep) bool {
	return d.retry
}

// engineFailingInvoke makes the adapter call fail with err, after ending the
// run first when stop is true.
func engineFailingInvoke(stop bool, err error) func(*testing.T, *engineR5Env) {
	return func(_ *testing.T, env *engineR5Env) {
		env.engine.adapters = engineR5Adapters{env.engine.adapters, func(context.Context, string, adapter.InvokeRequest) (adapter.InvokeResponse, error) {
			if stop {
				env.cancel()
			}
			return adapter.InvokeResponse{}, err
		}}
	}
}

func engineInterruptedReadSetup(retry, stop bool, err error) func(*testing.T, *engineR5Env) {
	return func(t *testing.T, env *engineR5Env) {
		engineR5Replace(t, env, engineInterruptedReadDefinition{env.fixture.definition, retry})
		engineFailingInvoke(stop, err)(t, env)
	}
}

// TestEngineLeavesAnInterruptedReadForTheNextRun stops the run during a
// read-only call of a definition that opts in. Nothing is written after the
// claim, so the step stays running exactly as a crash leaves it.
func TestEngineLeavesAnInterruptedReadForTheNextRun(t *testing.T) {
	cut := &adapter.InvocationError{MayHaveSideEffects: false, Cause: context.Canceled}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"invocation error", cut},
		{"run context error", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := engineR5NewEnv(t, engineR5Options{})
			engineInterruptedReadSetup(true, true, tc.err)(t, env)
			_, err := env.engine.Advance(env.ctx, env.id)
			engineR5ExpectErr(t, err, "context canceled")
			if writes := env.store.engineR5Writes(); len(writes) != 2 {
				t.Fatalf("durable writes = %q, want only the seed and the claim", writes)
			}
			record := env.store.engineR5Record(t, 1)
			if record.Status != protocolstate.OperationRunning || record.Steps[0].Status != protocolstate.StepRunning {
				t.Errorf("claim = %s/%s, want running/running", record.Status, record.Steps[0].Status)
			}
			if record.Steps[0].Attempt != 1 || len(record.Error) != 0 || len(record.Steps[0].Error) != 0 {
				t.Errorf("claim attempt %d, errors %s %s; want the first attempt without errors", record.Steps[0].Attempt, record.Error, record.Steps[0].Error)
			}
		})
	}
}

// TestEngineStillFailsOtherInterruptedCalls keeps the existing failure for a
// call the opt-in does not cover: a definition without it, a step it
// declines, a failure while the run is still live and a mutating call.
func TestEngineStillFailsOtherInterruptedCalls(t *testing.T) {
	invocation := protocolError("core.adapter.invocation_failed", "provider_failure", "The adapter call failed before a side effect was confirmed.", "engine-r5", false, "inspect_operation", true)
	refused := errors.New("refused")
	stopped := func(t *testing.T, env *engineR5Env) { engineFailingInvoke(true, context.Canceled)(t, env) }
	for _, tc := range []engineR5ErrorCase{
		{name: "definition without the opt-in", setup: stopped},
		{name: "definition declines the step", setup: engineInterruptedReadSetup(false, true, context.Canceled)},
		{name: "run still live", setup: engineInterruptedReadSetup(true, false, refused)},
		{name: "mutating call", options: engineR5Options{mutating: true}, setup: engineInterruptedReadSetup(true, true, refused)},
	} {
		tc.write, tc.wantStatus, tc.wantStep, tc.wantOp, tc.wantStepErr = 2, protocolstate.OperationFailed, protocolstate.StepFailed, invocation, invocation
		t.Run(tc.name, func(t *testing.T) { engineR5RunErrorCase(t, tc) })
	}
}

// engineLastReadDefinition keeps interrupted reads and says whether one that
// has used its last attempt fails the operation.
type engineLastReadDefinition struct {
	engineInterruptedReadDefinition
	fail bool
}

func (d engineLastReadDefinition) FailInterruptedLastRead() bool { return d.fail }

// TestEngineFailsAnInterruptedLastReadOnlyOnRequest stops the run during a
// read on its first attempt. Only a definition that asks for it fails a read
// that the attempt limit keeps from being repeated.
func TestEngineFailsAnInterruptedLastReadOnlyOnRequest(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int
		wrap  func(engineInterruptedReadDefinition) Definition
		want  protocolstate.OperationStatus
	}{
		{"last attempt, no preference", 1, func(d engineInterruptedReadDefinition) Definition { return d }, protocolstate.OperationRunning},
		{"last attempt, keep", 1, func(d engineInterruptedReadDefinition) Definition { return engineLastReadDefinition{d, false} }, protocolstate.OperationRunning},
		{"last attempt, fail", 1, func(d engineInterruptedReadDefinition) Definition { return engineLastReadDefinition{d, true} }, protocolstate.OperationFailed},
		{"attempt left, fail", 2, func(d engineInterruptedReadDefinition) Definition { return engineLastReadDefinition{d, true} }, protocolstate.OperationRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := engineR5NewEnv(t, engineR5Options{})
			engineR5Replace(t, env, tc.wrap(engineInterruptedReadDefinition{env.fixture.definition, true}))
			engineFailingInvoke(true, context.Canceled)(t, env)
			env.engine.maxStepAttempts = tc.limit
			// A kept read also returns the run's own cancellation.
			left, _ := env.engine.Advance(env.ctx, env.id)
			if left.Record.Status != tc.want {
				t.Errorf("operation = %s, want %s", left.Record.Status, tc.want)
			}
		})
	}
}

// engineRefusingDefinition refuses every dispatch, after ending the run.
type engineRefusingDefinition struct {
	engineInterruptedReadDefinition
	stop func()
}

func (d engineRefusingDefinition) BeforeAdapterDispatch(context.Context, store.OperationRecord, store.OperationStep) error {
	d.stop()
	return errors.New("refused")
}

// TestEngineLeavesAReadWhoseDispatchCheckWasCutShort pins that a last check
// refused after the run ended keeps a read like a failed call does. The refusal
// stands while the run is live, for a mutating call and for a step that the
// definition does not keep.
func TestEngineLeavesAReadWhoseDispatchCheckWasCutShort(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		stop, retry, mutating bool
		want                  protocolstate.OperationStatus
	}{
		{"stopped read", true, true, false, protocolstate.OperationRunning},
		{"live read", false, true, false, protocolstate.OperationFailed},
		{"stopped mutating call", true, true, true, protocolstate.OperationFailed},
		{"declined read", true, false, false, protocolstate.OperationFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := engineR5NewEnv(t, engineR5Options{mutating: tc.mutating})
			stop := func() {}
			if tc.stop {
				stop = env.cancel
			}
			engineR5Replace(t, env, engineRefusingDefinition{engineInterruptedReadDefinition{env.fixture.definition, tc.retry}, stop})
			left, err := env.engine.Advance(env.ctx, env.id)
			if left.Record.Status != tc.want || errors.Is(err, context.Canceled) != (tc.want == protocolstate.OperationRunning) {
				t.Errorf("operation = %s, %v; want %s", left.Record.Status, err, tc.want)
			}
			if code := errorCode(left.Record.Error); tc.want == protocolstate.OperationFailed && code != "core.workflow.dispatch_guard_failed" {
				t.Errorf("failure code = %s", code)
			}
		})
	}
}
