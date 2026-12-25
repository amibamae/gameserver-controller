package proxmoxhosting

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"
)

const (
	lostStart       = "the reply to the start request was lost or unclear"
	unresolvedStart = "an earlier start request is unresolved; the guest's state may still change"
	taskStillRuns   = "the Proxmox task is still running"
	startBlocksStop = "an earlier start of this Proxmox guest is unresolved; no request was sent"
)

var startSent = ok(`{"data":"` + startUPID + `"}`)

func finished(upid string) reply { return taskReply(upid, "101", "stopped", "OK") }

func TestPowerFollowsTheTaskAndConfirmsTheGuest(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{
		statusPath: {stopped, running},
		startPath:  {ok(`{"data":"` + startUPID + `"}`)},
		startTask:  {taskReply(startUPID, "101", "running", ""), finished(startUPID)},
		stopPath:   {ok(`{"data":"` + stopUPID + `"}`)},
		stopTask:   {finished(stopUPID)},
	})
	f.checkPower(t, "start", capabilityStart, wantPower{outcome: "completed", state: "active", upid: startUPID,
		calls: []string{statusPath, tasksPath, startPath, startTask, startTask, statusPath}})
	f.checkPower(t, "start again", capabilityStart, wantPower{outcome: "completed", state: "active", calls: []string{statusPath}})
	f.proxmox.set(statusPath, running, stopped)
	f.checkPower(t, "stop", capabilityStop, wantPower{outcome: "completed", state: "stopped", upid: stopUPID,
		calls: []string{statusPath, tasksPath, stopPath, stopTask, statusPath}})
	if got := f.proxmox.bodies[stopPath]; got != "timeout=75" {
		t.Fatalf("shutdown form = %q, want only the timeout", got)
	}
	f.checkPower(t, "stop again", capabilityStop, wantPower{outcome: "completed", state: "stopped", calls: []string{statusPath}})
}

func TestPowerSendsNothingToAGuestInAnUnclearState(t *testing.T) {
	for _, capability := range []string{capabilityStart, capabilityStop} {
		f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {guestReply("running", "paused")}})
		f.checkPower(t, capability, capability, wantPower{outcome: "outcome_unknown", state: "unknown",
			diagnostic: "the guest is locked, paused or in an unrecognized state; no request was sent", calls: []string{statusPath}})
	}
}

// TestLostReplyIsNeverSentTwice covers a request that Proxmox received but
// whose reply never arrived, then took effect.
func TestLostReplyIsNeverSentTwice(t *testing.T) {
	tests := []struct {
		name, capability, action, route string
		before, after                   reply
		state                           string
	}{
		{"start", capabilityStart, "start", startPath, stopped, running, "active"},
		{"stop", capabilityStop, "stop", stopPath, running, stopped, "stopped"},
	}
	for _, tt := range tests {
		for name, answer := range map[string]reply{
			"dropped": lost, "server error": {http.StatusInternalServerError, ""},
			"no task ID": ok(`{"data":null}`), "timeout": {http.StatusRequestTimeout, ""},
			"another node":  ok(`{"data":"UPID:pve02:00001A2B:0012D687:5F8A1B2C:qmstart:101:gsc@pve!controller:"}`),
			"another guest": ok(`{"data":"UPID:pve01:00001A2B:0012D687:5F8A1B2C:qmstart:102:gsc@pve!controller:"}`),
			"HA task":       ok(`{"data":"UPID:pve01:00001A2B:0012D687:5F8A1B2C:hastart:101:gsc@pve!controller:"}`),
		} {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {tt.before}, tt.route: {answer}})
				f.checkPower(t, "first", tt.capability, wantPower{outcome: "outcome_unknown", state: "unknown",
					diagnostic: "the reply to the " + tt.action + " request was lost or unclear", calls: []string{statusPath, tasksPath, tt.route}})
				unresolved := wantPower{outcome: "outcome_unknown", state: "unknown", calls: []string{tasksPath, statusPath},
					diagnostic: "an earlier " + tt.action + " request is unresolved; the guest's state may still change"}
				f.checkPower(t, "retry", tt.capability, unresolved)
				f.proxmox.set(statusPath, tt.after)
				f.checkPower(t, "retry after it took effect", tt.capability, wantPower{outcome: "completed", state: tt.state, calls: []string{tasksPath, statusPath}})
			})
		}
	}
}

// TestHoldLength pins the hold itself; other tests use the constant.
func TestHoldLength(t *testing.T) {
	if unresolvedHold != 10*time.Minute || unresolvedHold <= maximumShutdownTimeout {
		t.Fatalf("hold = %v, want 10m, longer than any shutdown timeout", unresolvedHold)
	}
}

// TestLostRequestIsRetriedOnlyAfterTheHold covers a request that never took
// effect. An early read cannot tell it from a task still running.
func TestLostRequestIsRetriedOnlyAfterTheHold(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {lost}})
	unresolved := wantPower{outcome: "outcome_unknown", state: "unknown", diagnostic: unresolvedStart, calls: []string{tasksPath, statusPath}}
	f.checkPower(t, "first", capabilityStart, wantPower{outcome: "outcome_unknown", state: "unknown", diagnostic: lostStart, calls: []string{statusPath, tasksPath, startPath}})

	firstLook := testClock.Add(time.Hour) // The hold starts here, not when the request was sent.
	f.now = firstLook
	f.checkPendingInspect(t, "first look", wantPower{state: "stopped", diagnostic: unresolvedStart, calls: []string{tasksPath, statusPath}})
	f.now = firstLook.Add(unresolvedHold - time.Second)
	f.checkPower(t, "retry inside the hold", capabilityStart, unresolved)

	f.now = firstLook.Add(unresolvedHold)
	f.proxmox.set(statusPath, guestReply("running", "paused"))
	f.checkPower(t, "retry with the guest unclear", capabilityStart, unresolved)

	f.proxmox.set(startPath, startSent)
	f.proxmox.set(startTask, finished(startUPID))
	f.proxmox.set(statusPath, stopped, stopped, running)
	f.checkPower(t, "retry after the hold", capabilityStart, wantPower{outcome: "completed", state: "active", upid: startUPID,
		calls: []string{tasksPath, statusPath, statusPath, tasksPath, startPath, startTask, statusPath}})
}

// TestInspectionSettlesAStart pins that an earlier start stops blocking a stop
// once the guest is seen running and Proxmox shows that its task is over.
func TestInspectionSettlesAStart(t *testing.T) {
	forbidden := reply{http.StatusForbidden, ""}
	tests := map[string]struct {
		sent, task  reply
		first       wantPower
		inspections []string
	}{
		"lost reply": {lost, forbidden, wantPower{outcome: "outcome_unknown", state: "unknown", diagnostic: lostStart,
			calls: []string{statusPath, tasksPath, startPath}}, []string{tasksPath, statusPath}},
		"unreadable task": {startSent, forbidden, wantPower{outcome: "outcome_unknown", state: "unknown", upid: startUPID, diagnostic: unresolvedStart,
			calls: []string{statusPath, tasksPath, startPath, startTask, tasksPath, statusPath}}, []string{startTask, tasksPath, statusPath}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, testCredentials{}, map[string][]reply{
				statusPath: {stopped}, startPath: {tt.sent}, startTask: {tt.task},
				stopPath: {ok(`{"data":"` + stopUPID + `"}`)}, stopTask: {finished(stopUPID)},
			})
			f.checkPower(t, "start", capabilityStart, tt.first)
			f.checkError(t, "stop while the start is unresolved", capabilityStop, startBlocksStop, tt.inspections...)
			f.proxmox.set(statusPath, running)
			settling := tt.inspections
			if name == "lost reply" {
				f.proxmox.set(tasksPath, taskListReply(listed(startUPID, false)))
				f.proxmox.set(startTask, finished(startUPID))
				settling = []string{tasksPath, startTask, statusPath}
			}
			f.checkPendingInspect(t, "inspection", wantPower{state: "active", calls: settling})
			f.proxmox.set(tasksPath, taskListReply())
			f.proxmox.set(statusPath, running, stopped)
			f.checkPower(t, "stop", capabilityStop, wantPower{outcome: "completed", state: "stopped", upid: stopUPID,
				calls: []string{statusPath, tasksPath, stopPath, stopTask, statusPath}})
		})
	}
}

// TestStopSettlesAnEarlierStart needs no inspection in between.
func TestStopSettlesAnEarlierStart(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{
		statusPath: {stopped, stopped, running, running, stopped}, startPath: {startSent}, startTask: {{http.StatusForbidden, ""}},
		stopPath: {ok(`{"data":"` + stopUPID + `"}`)}, stopTask: {finished(stopUPID)},
	})
	f.checkPower(t, "start", capabilityStart, wantPower{outcome: "outcome_unknown", state: "unknown", upid: startUPID, diagnostic: unresolvedStart,
		calls: []string{statusPath, tasksPath, startPath, startTask, tasksPath, statusPath}})
	f.checkPower(t, "stop", capabilityStop, wantPower{outcome: "completed", state: "stopped", upid: stopUPID,
		calls: []string{startTask, tasksPath, statusPath, statusPath, tasksPath, stopPath, stopTask, statusPath}})
}

func TestUnreadableGuestKeepsTheRequestPending(t *testing.T) {
	const unreadable = "the start request is unresolved and the guest could not be read"
	f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped, lost}, startPath: {lost}})
	f.checkPower(t, "start", capabilityStart, wantPower{outcome: "outcome_unknown", state: "unknown", diagnostic: lostStart, calls: []string{statusPath, tasksPath, startPath}})
	f.now = testClock.Add(unresolvedHold)
	if _, err := f.invoke(capabilityInspect); err == nil || err.Error() != "Proxmox guest inspection failed; the guest state is unknown" {
		t.Fatalf("inspect error = %v", err)
	}
	f.proxmox.set(statusPath, reply{http.StatusForbidden, ""})
	f.proxmox.takeCalls()
	f.checkPower(t, "retry", capabilityStart, wantPower{outcome: "outcome_unknown", state: "unknown", diagnostic: unreadable, calls: []string{tasksPath, statusPath}})
	f.checkError(t, "stop", capabilityStop, startBlocksStop, tasksPath, statusPath)
}

// TestRunningTaskIsResumed pins that a retry follows the known task and never
// sends a second request, and that the hold counts from the last time the
// task was seen running.
func TestRunningTaskIsResumed(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{
		statusPath: {stopped}, startPath: {startSent}, startTask: {taskReply(startUPID, "101", "running", "")},
	})
	f.adapter.config.TaskWait = 200 * time.Millisecond
	f.adapter.config.PollInterval = time.Second
	accepted := wantPower{outcome: "accepted", state: "stopped", upid: startUPID, diagnostic: taskStillRuns}
	accepted.calls = []string{statusPath, tasksPath, startPath, startTask, statusPath}
	f.checkPower(t, "start", capabilityStart, accepted)

	f.now = testClock.Add(2 * unresolvedHold)
	accepted.calls = []string{startTask, statusPath}
	f.checkPower(t, "retry", capabilityStart, accepted)
	f.checkPendingInspect(t, "inspection", wantPower{state: "stopped", upid: startUPID, diagnostic: unresolvedStart, calls: accepted.calls})
	f.checkError(t, "stop", capabilityStop, startBlocksStop, accepted.calls...)

	unknown := wantPower{outcome: "outcome_unknown", state: "unknown", upid: startUPID, diagnostic: unresolvedStart, calls: accepted.calls}
	f.proxmox.set(statusPath, guestReply("running", "paused"))
	f.checkPower(t, "retry with the guest unclear", capabilityStart, unknown)
	f.proxmox.set(statusPath, stopped)
	f.proxmox.set(startTask, reply{http.StatusForbidden, ""})
	unknown.calls = []string{startTask, tasksPath, statusPath}
	f.checkPower(t, "retry with the task unreadable", capabilityStart, unknown)

	f.proxmox.set(startTask, finished(startUPID))
	f.proxmox.set(statusPath, running)
	f.checkPower(t, "retry after the task ended", capabilityStart, wantPower{outcome: "completed", state: "active", upid: startUPID, calls: accepted.calls})
	f.checkInspect(t, "settled", "active")
}

// TestHoldStartsWhenTheTaskStopsLookingActive pins that no old timestamp can
// expire the hold in the call that loses sight of the task.
func TestHoldStartsWhenTheTaskStopsLookingActive(t *testing.T) {
	forbidden, runs := reply{http.StatusForbidden, ""}, taskReply(startUPID, "101", "running", "")
	unknown := wantPower{outcome: "outcome_unknown", state: "unknown", upid: startUPID, diagnostic: unresolvedStart, calls: []string{startTask, tasksPath, statusPath}}
	accepted := wantPower{outcome: "accepted", state: "stopped", upid: startUPID, diagnostic: taskStillRuns, calls: []string{startTask, startTask, statusPath}}
	start := func(t *testing.T, first ...reply) *fixture {
		f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {startSent}, startTask: first})
		if _, err := f.invoke(capabilityStart); err != nil {
			t.Fatal(err)
		}
		f.proxmox.takeCalls()
		return f
	}
	t.Run("running, then a failed poll", func(t *testing.T) {
		f := start(t, forbidden)
		f.now = testClock.Add(unresolvedHold)
		f.proxmox.set(startTask, runs, forbidden)
		f.checkPower(t, "retry", capabilityStart, accepted)
		f.checkPower(t, "next retry", capabilityStart, unknown)
	})
	t.Run("quiet since it ran", func(t *testing.T) {
		f := start(t, runs, forbidden)
		f.now = testClock.Add(2 * unresolvedHold)
		f.checkPower(t, "first failed look", capabilityStart, unknown)
		f.now = f.now.Add(unresolvedHold - time.Second)
		f.checkError(t, "stop inside the hold", capabilityStop, startBlocksStop, startTask, tasksPath, statusPath)
		f.now = f.now.Add(time.Second)
		f.checkPendingInspect(t, "after the hold", wantPower{state: "stopped", calls: []string{startTask, tasksPath, statusPath}})
	})
}

// TestRunningTaskBlocksTheOppositeAction: the guest is already active, but
// its start task has not ended.
func TestRunningTaskBlocksTheOppositeAction(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{
		statusPath: {stopped, running}, startPath: {startSent}, startTask: {taskReply(startUPID, "101", "running", ""), {http.StatusForbidden, ""}},
	})
	f.checkPower(t, "start", capabilityStart, wantPower{outcome: "completed", state: "active", upid: startUPID,
		calls: []string{statusPath, tasksPath, startPath, startTask, startTask, statusPath}})
	f.proxmox.set(startTask, taskReply(startUPID, "101", "running", ""))
	f.checkError(t, "stop while the task runs", capabilityStop, startBlocksStop, startTask, statusPath)
	f.proxmox.set(startTask, finished(startUPID))
	f.checkPendingInspect(t, "after the task ended", wantPower{state: "active", calls: []string{startTask, statusPath}})
}

// TestFinishedTaskWithoutEffectIsNotRepeated pins that a finished task does
// not free the guest for a second request: its effect may still follow.
func TestFinishedTaskWithoutEffectIsNotRepeated(t *testing.T) {
	const notReached = "the guest did not reach the requested state"
	forbidden := reply{http.StatusForbidden, ""}
	tests := map[string]struct {
		task, after reply
		diagnostic  string
		// listed is set if the task list has to be read too.
		listed bool
	}{
		"task failed":      {taskReply(startUPID, "101", "stopped", "start failed"), stopped, "the Proxmox task failed and " + notReached, false},
		"guest unchanged":  {finished(startUPID), stopped, "the Proxmox task finished but " + notReached, false},
		"guest unreadable": {finished(startUPID), forbidden, "the start request is unresolved and the guest could not be read", false},
		"another guest":    {taskReply(startUPID, "102", "stopped", "OK"), stopped, unresolvedStart, true},
		"unknown status":   {taskReply(startUPID, "101", "queued", ""), stopped, unresolvedStart, true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, testCredentials{}, map[string][]reply{
				statusPath: {stopped, tt.after}, startPath: {startSent}, startTask: {tt.task},
			})
			f.adapter.config.TaskWait = 200 * time.Millisecond
			f.adapter.config.PollInterval = time.Second
			look := []string{startTask, statusPath}
			if tt.listed {
				look = []string{startTask, tasksPath, statusPath}
			}
			want := wantPower{outcome: "outcome_unknown", state: "unknown", upid: startUPID, diagnostic: tt.diagnostic,
				calls: append([]string{statusPath, tasksPath, startPath}, look...)}
			f.checkPower(t, "start", capabilityStart, want)
			want.calls = look
			f.checkPower(t, "retry", capabilityStart, want)
		})
	}
}

// TestHighAvailabilityGuestGetsNoRequest: Proxmox would only queue the change
// for the HA manager, so its task proves nothing.
func TestHighAvailabilityGuestGetsNoRequest(t *testing.T) {
	const refused = "the Proxmox guest is managed by high availability, which this adapter does not support; no request was sent"
	managed := func(status string) reply {
		return ok(`{"data":{"vmid":101,"name":"paper-staging","status":"` + status + `","qmpstatus":"` + status + `","ha":{"managed":1}}}`)
	}
	f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {managed("stopped")}})
	f.checkInspect(t, "inspect", "stopped")
	f.checkError(t, "start", capabilityStart, refused, statusPath)
	f.proxmox.set(statusPath, managed("running"))
	f.checkError(t, "stop", capabilityStop, refused, statusPath)
}

func TestRejectedRequestLeavesNothingPending(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {{http.StatusForbidden, ""}}})
	for _, attempt := range []string{"first", "second"} {
		f.checkError(t, attempt, capabilityStart, "Proxmox did not accept the start request", statusPath, tasksPath, startPath)
	}
}

// secondUseFails lends the token for the two reads and then fails, before
// or after the power request ran.
type secondUseFails struct {
	uses     int
	afterUse bool
}

func (c *secondUseFails) WithCredential(reference string, use func([]byte) error) error {
	c.uses++
	if c.uses != 3 {
		return testCredentials{}.WithCredential(reference, use)
	}
	if c.afterUse {
		return testCredentials{afterUse: errors.New("cleanup failed")}.WithCredential(reference, use)
	}
	return errors.New("no credential")
}

func TestTokenFailureAroundTheRequest(t *testing.T) {
	script := func() map[string][]reply {
		return map[string][]reply{statusPath: {stopped, running}, startPath: {ok(`{"data":"` + startUPID + `"}`)}, startTask: {finished(startUPID)}}
	}
	before := newFixture(t, &secondUseFails{}, script())
	before.checkError(t, "before", capabilityStart, "the Proxmox API token is unavailable or has changed; no request was sent", statusPath, tasksPath)
	after := newFixture(t, &secondUseFails{afterUse: true}, script())
	after.checkPower(t, "after", capabilityStart, wantPower{outcome: "completed", state: "active", upid: startUPID,
		calls: []string{statusPath, tasksPath, startPath, startTask, statusPath}})
}

func TestConcurrentStartsSendOneRequest(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{
		statusPath: {stopped}, startPath: {ok(`{"data":"` + startUPID + `"}`)},
		startTask: {taskReply(startUPID, "101", "running", ""), taskReply(startUPID, "101", "running", ""), finished(startUPID)},
	})
	f.proxmox.onFinish = &running
	f.adapter.config.PollInterval = 20 * time.Millisecond
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			response, err := f.registry.Invoke(context.Background(), testAdapterID, request(capabilityStart, inputFor("pve01/101")))
			if err != nil || response.Result.Outcome != "completed" {
				t.Errorf("start = %s, %v", response.Result.Outcome, err)
			}
		})
	}
	group.Wait()
	sent := 0
	for _, call := range f.proxmox.takeCalls() {
		if call == startPath {
			sent++
		}
	}
	if sent != 1 {
		t.Fatalf("start requests = %d, want 1", sent)
	}
}
