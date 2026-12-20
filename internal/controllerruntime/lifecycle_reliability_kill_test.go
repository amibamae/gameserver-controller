package controllerruntime_test

import (
	"fmt"
	"testing"
	"time"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
)

// killWindow is the span of seeded kill moments, counted from a serving
// controller about to receive the wake. killedCallDelay slows every reply of
// the wake, so that many kills land while a call is outstanding.
const (
	killWindow      = 800 * time.Millisecond
	killedCallDelay = 20 * time.Millisecond
)

var wakeCapabilities = []string{"game.compatibility.check", "storage.object.get", "hosting.instance.create",
	"hosting.instance.wait", "hosting.bootstrap.deliver", "hosting.bootstrap.inspect", "game.install", "game.restore",
	"game.restore.inspect", "execution.unit.create", "execution.unit.start", "execution.unit.inspect", "game.readiness.check"}

// killedWake is the wake the killable controller process is sent.
type killedWake struct {
	Secret string `json:"secret"`
	Key    string `json:"key"`
	Backup string `json:"backup"`
}

// scenarioControllerKilled kills the controller process at a seeded moment
// around or during a wake, restarts it and resends the wake. A client that
// was answered before the kill must get the same operation. The wake may
// recover or stop safely; the invariants decide which is safe.
func scenarioControllerKilled(w *wakeTrial) {
	w.open(false)
	delays := map[string]time.Duration{}
	for _, capability := range wakeCapabilities {
		delays[capability] = killedCallDelay
	}
	w.fixture.DelayReplies(w.t, delays)
	after := time.Duration(w.random.Int64N(int64(killWindow)))
	w.record.Detail = fmt.Sprintf("killed after %dms", after.Milliseconds())
	w.h.close(w.t)
	w.started = time.Now()
	killable := w.fixture.StartKillableController(w.t, w.h.ctx, "TestHelperKillableWakeController",
		killedWake{Secret: w.h.secret, Key: "wake", Backup: w.backup})
	time.Sleep(after)
	answered := killable.Kill(w.t)
	w.restart()
	id := w.accept("wake")
	if answered != "" && answered != id {
		w.violate("one_operation_per_wake", "wake answered with operation %s before the kill is %s after it", answered, id)
	}
	w.expect(w.settle(id), outcomeSuccess, outcomeSafeRefusal)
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
