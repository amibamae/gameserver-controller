package controllerruntime_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// killedCallDelay slows every reply of the wake, so that a kill soon after a
// call was made lands while its reply is outstanding. killJitter is the span
// of seeded moments after the call; it passes the reply, so some kills land
// between two calls.
const (
	killedCallDelay = 40 * time.Millisecond
	killJitter      = 50 * time.Millisecond
)

const unitStartCall = "execution.unit.start"

// provedRestart is the only order of execution calls in which a wake may
// start its unit twice: the first start was lost, an inspection found the
// unit stopped, and the second start ran. A blind second start has no
// inspection before it. A start of a running unit is refused, which takes
// one more inspection to settle.
var provedRestart = []string{"execution.unit.create", unitStartCall, "execution.unit.inspect", unitStartCall, "execution.unit.inspect"}

// killOffset is how long after its target call a round kills the controller.
// The one kill of the smoke suite, round 0, stays well within the call's
// delay, so that it lands during the call also on a slow machine.
func killOffset(round int, random *rand.Rand) time.Duration {
	span := killJitter
	if round == 0 {
		span = killedCallDelay / 4
	}
	return time.Duration(random.Int64N(int64(span)))
}

// killedWake is the wake the killable controller process is sent.
type killedWake struct {
	Secret string `json:"secret"`
	Key    string `json:"key"`
	Backup string `json:"backup"`
}

// killTarget is the call after which a round of scenarios kills the
// controller, or "" to kill it as the wake is sent. Each round takes the
// next one, so a run covers all of them and the smoke suite, round 0, kills
// during the VM create.
func killTarget(round int) string {
	const create = 2
	calls := runtime.ManagementReferenceWakeCalls()
	index := (round + create) % (len(calls) + 1)
	if index == len(calls) {
		return ""
	}
	return calls[index].Capability
}

// scenarioControllerKilled kills the controller process around one call of a
// wake, restarts it and resends the wake. The wake must keep its operation
// and either finish or wait for an operator at the killed call.
func scenarioControllerKilled(w *wakeTrial) {
	w.open(false)
	calls := runtime.ManagementReferenceWakeCalls()
	delays := map[string]time.Duration{}
	for _, call := range calls {
		delays[call.Capability] = killedCallDelay
	}
	w.fixture.DelayReplies(w.t, delays)
	target, after := killTarget(w.round), killOffset(w.round, w.random)
	w.record.Detail = fmt.Sprintf("aimed %s after call %q", after.Round(time.Millisecond), target)
	w.h.close(w.t)
	earlier := len(w.fixture.ExecutionCalls(w.t))
	killable := w.fixture.StartKillableController(w.t, w.h.ctx, "TestHelperKillableWakeController",
		killedWake{Secret: w.h.secret, Key: "wake", Backup: w.backup})
	w.started = time.Now()
	if target != "" {
		killable.WaitCall(w.t, w.h.ctx, target, w.before[target]+1)
	}
	time.Sleep(after)
	answered := killable.Kill(w.t)
	killed := w.fixture.ReadKilledWake(w.t)
	w.record.Killed = killed.Moment()
	w.record.Detail += ", landed " + w.record.Killed
	w.restart()
	w.record.Retries++
	id := w.accept("wake")
	for _, earlier := range []string{answered, killed.OperationID} {
		if earlier != "" && earlier != id {
			w.violate("one_operation_per_wake", "wake was operation %s before the kill and is %s after it", earlier, id)
		}
	}
	record := w.settle(id)
	restarted := provedRestartOf(killed.Capability, record.Status == protocolstate.OperationSucceeded, w.fixture.ExecutionCalls(w.t)[earlier:])
	if err := repeatedWrite(calls, restarted, w.before, w.fixture.CapabilityCounts(w.t)); err != nil {
		w.violate("no_repeated_write", "%v", err)
	}
	w.expect(record, outcomeSuccess, outcomeSafeRefusal)
	if w.record.Outcome == outcomeSafeRefusal {
		if err := heldAtKilledCall(record, w.fixture.LockOwner(w.t, w.h.controller), killed.Capability, calls); err != nil {
			w.violate("expected_outcome", "%v", err)
		}
	}
}

// heldAtKilledCall checks that a wake that did not finish waits for an
// operator with the server locked, because it was killed during a call that
// changes something and whose effect is unknown.
func heldAtKilledCall(record store.OperationRecord, lockOwner, killed string, calls []runtime.ManagementReferenceWakeCall) error {
	if record.Status != protocolstate.OperationNeedsOperator {
		return fmt.Errorf("unfinished wake ended %s, want %s", record.Status, protocolstate.OperationNeedsOperator)
	}
	if lockOwner != record.OperationID {
		return fmt.Errorf("the server lock of held wake %s belongs to %q", record.OperationID, lockOwner)
	}
	for _, step := range record.Steps {
		if step.Status == protocolstate.StepSucceeded {
			continue
		}
		if !writes(calls, step.CapabilityName) {
			return fmt.Errorf("wake is held at %s (%s), which only reads", step.CapabilityName, step.Status)
		}
		if step.Status != protocolstate.StepOutcomeUnknown || step.CapabilityName != killed {
			return fmt.Errorf("wake is held at %s (%s), but was killed at %q", step.CapabilityName, step.Status, killed)
		}
		return nil
	}
	return fmt.Errorf("wake %s is held with every step done", record.OperationID)
}

func writes(calls []runtime.ManagementReferenceWakeCall, capability string) bool {
	for _, call := range calls {
		if call.Capability == capability {
			return call.Writes
		}
	}
	return false
}

// provedRestartOf reports whether a wake killed at killedAt may have started
// its unit twice: it succeeded, and its execution calls are provedRestart.
func provedRestartOf(killedAt string, succeeded bool, executionCalls []string) bool {
	return killedAt == unitStartCall && succeeded && slices.Equal(executionCalls, provedRestart)
}

// repeatedWrite reports a call that changes something and was repeated since
// before without proof that the first one had no effect. Only the unit start
// has such a proof; restarted is whether the wake has it.
func repeatedWrite(calls []runtime.ManagementReferenceWakeCall, restarted bool, before, after map[string]int) error {
	made := func(capability string) int { return after[capability] - before[capability] }
	for _, call := range calls {
		allowed := 1
		if call.Capability == unitStartCall && restarted {
			allowed = 2
		}
		if count := made(call.Capability); call.Writes && count > allowed {
			return fmt.Errorf("%s was called %d times for one wake, want at most %d", call.Capability, count, allowed)
		}
	}
	return nil
}

// TestHelperKillableWakeController is the controller process that
// scenarioControllerKilled kills. It accepts one wake through the management
// API and runs it until it is killed.
func TestHelperKillableWakeController(t *testing.T) {
	var wake killedWake
	helper, controller, requested := runtime.OpenKillableHelper(t, &wake)
	if !requested {
		return
	}
	h := serveReferenceHTTP(t, controller)
	h.secret = wake.Secret
	helper.Ready(t)
	helper.RecordReply(t, acceptedProvisionID(t, h.send(t, referenceSubmission{"server.provision", wake.Key,
		runtime.ManagementReferenceWakeRequest(t, wake.Backup)})))
	<-h.ctx.Done()
	t.Fatal("the test did not kill this controller")
}
