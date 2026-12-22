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
	unresolvedStart = "an earlier start request is unresolved; inspect the guest before retrying"
	taskPending     = "the Proxmox task has not been seen to finish"
)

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
		calls: []string{statusPath, startPath, startTask, startTask, statusPath}})
	f.checkPower(t, "start again", capabilityStart, wantPower{outcome: "completed", state: "active", calls: []string{statusPath}})
	f.proxmox.set(statusPath, running, stopped)
	f.checkPower(t, "stop", capabilityStop, wantPower{outcome: "completed", state: "stopped", upid: stopUPID,
		calls: []string{statusPath, stopPath, stopTask, statusPath}})
	if got := f.proxmox.bodies[stopPath]; got != "timeout=90" {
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
			"another node": ok(`{"data":"UPID:pve02:00001A2B:0012D687:5F8A1B2C:qmstart:101:gsc@pve!controller:"}`),
		} {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {tt.before}, tt.route: {answer}})
				f.checkPower(t, "first", tt.capability, wantPower{outcome: "outcome_unknown", state: "unknown",
					diagnostic: "the reply to the " + tt.action + " request was lost or unclear", calls: []string{statusPath, tt.route}})
				unresolved := wantPower{outcome: "outcome_unknown", state: "unknown", calls: []string{statusPath},
					diagnostic: "an earlier " + tt.action + " request is unresolved; inspect the guest before retrying"}
				f.checkPower(t, "retry", tt.capability, unresolved)
				f.proxmox.set(statusPath, tt.after)
				f.checkPower(t, "retry after it took effect", tt.capability, wantPower{outcome: "completed", state: tt.state, calls: []string{statusPath}})
			})
		}
	}
}

// TestLostRequestIsRetriedOnlyAfterTheHold covers a request that never took
// effect. An early inspection cannot tell it from a task still running.
func TestLostRequestIsRetriedOnlyAfterTheHold(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {lost}})
	unresolved := wantPower{outcome: "outcome_unknown", state: "unknown", diagnostic: unresolvedStart, calls: []string{statusPath}}
	f.checkPower(t, "first", capabilityStart, wantPower{outcome: "outcome_unknown", state: "unknown", diagnostic: lostStart, calls: []string{statusPath, startPath}})

	f.now = testClock.Add(unresolvedHold - time.Second)
	f.checkInspect(t, "early inspection", "stopped")
	f.checkPower(t, "retry inside the hold", capabilityStart, unresolved)

	f.now = testClock.Add(unresolvedHold)
	f.checkPower(t, "retry without an inspection", capabilityStart, unresolved)
	f.proxmox.set(statusPath, guestReply("running", "paused"))
	f.checkInspect(t, "unclear inspection", "unknown")
	f.proxmox.set(statusPath, stopped)
	f.checkPower(t, "retry after an unclear inspection", capabilityStart, unresolved)

	f.checkInspect(t, "late inspection", "stopped")
	f.proxmox.set(startPath, ok(`{"data":"`+startUPID+`"}`))
	f.proxmox.set(startTask, finished(startUPID))
	f.proxmox.set(statusPath, stopped, running)
	f.checkPower(t, "retry after the hold", capabilityStart, wantPower{outcome: "completed", state: "active", upid: startUPID,
		calls: []string{statusPath, startPath, startTask, statusPath}})
}

func TestInspectionSettlesALostStartThatWorked(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{
		statusPath: {stopped}, startPath: {lost},
		stopPath: {ok(`{"data":"` + stopUPID + `"}`)}, stopTask: {finished(stopUPID)},
	})
	f.checkPower(t, "start", capabilityStart, wantPower{outcome: "outcome_unknown", state: "unknown", diagnostic: lostStart, calls: []string{statusPath, startPath}})
	f.checkError(t, "stop while the start is unresolved", capabilityStop, "an earlier start of this Proxmox guest is unresolved; no request was sent")
	f.proxmox.set(statusPath, running)
	f.checkInspect(t, "inspection", "active")
	f.proxmox.set(statusPath, running, stopped)
	f.checkPower(t, "stop", capabilityStop, wantPower{outcome: "completed", state: "stopped", upid: stopUPID,
		calls: []string{statusPath, stopPath, stopTask, statusPath}})
}

func TestUnresolvedRetryNeedsAReadableGuest(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped, lost}, startPath: {lost}})
	f.checkPower(t, "start", capabilityStart, wantPower{outcome: "outcome_unknown", state: "unknown", diagnostic: lostStart, calls: []string{statusPath, startPath}})
	if _, err := f.invoke(capabilityStart); err == nil || err.Error() != "Proxmox guest inspection failed; the guest state is unknown" {
		t.Fatalf("error = %v", err)
	}
}

// TestUnfinishedTaskIsResumed pins that a retry follows the known task, even
// after inspections, and never sends a second request.
func TestUnfinishedTaskIsResumed(t *testing.T) {
	for name, unfinished := range map[string]reply{
		"still running": taskReply(startUPID, "101", "running", ""),
		"unreadable":    {http.StatusForbidden, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, testCredentials{}, map[string][]reply{
				statusPath: {stopped}, startPath: {ok(`{"data":"` + startUPID + `"}`)}, startTask: {unfinished},
			})
			f.adapter.config.TaskWait = 200 * time.Millisecond
			f.adapter.config.PollInterval = time.Second
			accepted := wantPower{outcome: "accepted", state: "stopped", upid: startUPID, diagnostic: taskPending}
			accepted.calls = []string{statusPath, startPath, startTask}
			f.checkPower(t, "start", capabilityStart, accepted)
			f.now = testClock.Add(unresolvedHold)
			f.checkInspect(t, "inspection", "stopped")
			accepted.calls = []string{startTask}
			f.checkPower(t, "retry", capabilityStart, accepted)
			f.proxmox.set(startTask, finished(startUPID))
			f.proxmox.set(statusPath, running)
			f.checkPower(t, "retry after the task ended", capabilityStart, wantPower{outcome: "completed", state: "active", upid: startUPID,
				calls: []string{startTask, statusPath}})
		})
	}
}

func TestFinishedTaskMustChangeTheEnrolledGuest(t *testing.T) {
	const notReached = "the Proxmox task finished but the guest did not reach the requested state"
	tests := map[string]struct {
		task       reply
		after      reply
		upid       string
		diagnostic string
		reads      int
	}{
		"task failed":      {taskReply(startUPID, "101", "stopped", "start failed"), stopped, startUPID, notReached, 1},
		"guest unchanged":  {finished(startUPID), stopped, startUPID, notReached, 1},
		"guest unreadable": {finished(startUPID), reply{http.StatusForbidden, ""}, startUPID, "the Proxmox task finished but the guest could not be read", 1},
		"another guest":    {taskReply(startUPID, "102", "stopped", "OK"), running, "", "Proxmox returned a task for a different guest", 0},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, testCredentials{}, map[string][]reply{
				statusPath: {stopped, tt.after}, startPath: {ok(`{"data":"` + startUPID + `"}`)}, startTask: {tt.task},
			})
			calls := []string{statusPath, startPath, startTask}
			for range tt.reads {
				calls = append(calls, statusPath)
			}
			f.checkPower(t, name, capabilityStart, wantPower{outcome: "outcome_unknown", state: "unknown", upid: tt.upid, diagnostic: tt.diagnostic, calls: calls})
		})
	}
}

func TestRejectedRequestLeavesNothingPending(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {{http.StatusForbidden, ""}}})
	for _, attempt := range []string{"first", "second"} {
		f.checkError(t, attempt, capabilityStart, "Proxmox did not accept the start request", statusPath, startPath)
	}
}

// secondUseFails lends the token for the state read and then fails, before
// or after the power request ran.
type secondUseFails struct {
	uses     int
	afterUse bool
}

func (c *secondUseFails) WithCredential(reference string, use func([]byte) error) error {
	c.uses++
	if c.uses != 2 {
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
	before.checkError(t, "before", capabilityStart, "the Proxmox API token is unavailable; no request was sent", statusPath)
	after := newFixture(t, &secondUseFails{afterUse: true}, script())
	after.checkPower(t, "after", capabilityStart, wantPower{outcome: "completed", state: "active", upid: startUPID,
		calls: []string{statusPath, startPath, startTask, statusPath}})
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
