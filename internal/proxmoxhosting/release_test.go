package proxmoxhosting

import (
	"errors"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// TestReachedStateDoesNotProveTheRequestIsOver: someone else brought the guest
// into the requested state while the request's own fate is unknown. If the
// opposite request were sent now, the first one could still arrive and undo it.
func TestReachedStateDoesNotProveTheRequestIsOver(t *testing.T) {
	const siblingStop = "UPID:pve01:00001A34:0012D694:5F8A1B33:qmshutdown:101:gsc@pve!other:"
	lists := map[string]func(powerCase) reply{
		"empty list":      func(powerCase) reply { return taskListReply() },
		"unreadable list": func(powerCase) reply { return forbidden },
		"ambiguous running task": func(c powerCase) reply {
			return taskListReply(listed(map[string]string{"start": siblingStart, "stop": siblingStop}[c.action], true))
		},
	}
	for name, c := range powerCases {
		opposite := powerCases[map[string]string{"start": "stop", "stop": "start"}[name]]
		for answer, list := range lists {
			t.Run(name+"/"+answer, func(t *testing.T) {
				f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {c.before}, c.send: {lost}, opposite.send: {lost}})
				f.outcome(t, c.capability)
				f.proxmox.set(tasksPath, list(c))
				f.proxmox.set(statusPath, c.after)
				f.proxmox.takeCalls()
				refused := "an earlier " + c.action + " of this Proxmox guest is unresolved; no request was sent"
				f.checkError(t, "opposite action", opposite.capability, refused, tasksPath, statusPath)
				f.now = f.now.Add(unresolvedHold)
				if _, err := f.invoke(capabilityInspect); err != nil {
					t.Fatal(err)
				}
				if answer == "empty list" {
					f.checkSaved(t, store.InstancePowerSettled, settledNeverSeen, "")
					return
				}
				f.checkSaved(t, store.InstancePowerPending, "", "")
			})
		}
	}
}

// TestHoldRestartsWhenALostTaskAppears: the time the task was missing says
// nothing about how long ago it ended.
func TestHoldRestartsWhenALostTaskAppears(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{
		statusPath: {running}, stopPath: {lost}, stopTask: {taskReply(stopUPID, "101", "stopped", "VM quit/powerdown failed - got timeout")},
	})
	f.outcome(t, capabilityStop)
	f.outcome(t, capabilityStop)
	f.now = f.now.Add(unresolvedHold - time.Second)
	f.proxmox.set(tasksPath, taskListReply(listed(stopUPID, false)))
	f.outcome(t, capabilityStop)
	f.proxmox.takeCalls()
	f.now = f.now.Add(unresolvedHold - time.Second)
	f.outcome(t, capabilityStop)
	if sent := f.sent(stopPath); sent != 0 {
		t.Fatalf("requests = %d, want none inside the new hold", sent)
	}
	f.now = f.now.Add(time.Second)
	f.outcome(t, capabilityStop)
	if sent := f.sent(stopPath); sent != 1 {
		t.Fatalf("requests = %d, want 1 after the new hold", sent)
	}
}

// TestHoldRestartsWhenSavingALostTaskReportsAnError: the task ID reached the
// disk, so the next call no longer sees a lost task to adopt.
func TestHoldRestartsWhenSavingALostTaskReportsAnError(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{
		statusPath: {running}, stopPath: {lost}, stopTask: {taskReply(stopUPID, "101", "stopped", "VM quit/powerdown failed - got timeout")},
	})
	f.outcome(t, capabilityStop)
	f.outcome(t, capabilityStop)
	f.now = f.now.Add(unresolvedHold - time.Second)
	f.proxmox.set(tasksPath, taskListReply(listed(stopUPID, false)))
	f.faults.recordSaved = errors.New("disk full")
	f.outcome(t, capabilityStop)
	f.faults.recordSaved = nil
	f.checkSaved(t, store.InstancePowerPending, "", stopUPID)
	f.proxmox.takeCalls()
	f.now = f.now.Add(time.Second)
	f.outcome(t, capabilityStop)
	if sent := f.sent(stopPath); sent != 0 {
		t.Fatalf("requests = %d, want none inside the new hold", sent)
	}
	f.now = f.now.Add(unresolvedHold)
	f.outcome(t, capabilityStop)
	if sent := f.sent(stopPath); sent != 1 {
		t.Fatalf("requests = %d, want 1 after the new hold", sent)
	}
}

// TestAmbiguousLostReplyStaysPending: ended tasks that could be this request
// or someone else's never release it, however long ago they were seen.
func TestAmbiguousLostReplyStaysPending(t *testing.T) {
	const secondStart = "UPID:pve01:00001A35:0012D695:5F8A1B34:qmstart:101:gsc@pve!controller:"
	for name, entries := range map[string][]string{
		"two of this token":    {listed(startUPID, false), listed(secondStart, false)},
		"one of another token": {listed(siblingStart, false)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {lost}})
			f.outcome(t, capabilityStart)
			f.proxmox.set(tasksPath, taskListReply(entries...))
			for range 3 {
				f.now = f.now.Add(unresolvedHold)
				f.outcome(t, capabilityStart)
			}
			f.checkSaved(t, store.InstancePowerPending, "", "")
			if sent := f.sent(startPath); sent != 1 {
				t.Fatalf("requests = %d, want 1", sent)
			}
		})
	}
}

// TestIntentPreparedBeforeAnotherRequestIsRefused: a second adapter for the
// same guest used the store between this one's preparation and its save.
func TestIntentPreparedBeforeAnotherRequestIsRefused(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {startSent}})
	f.proxmox.onRequest = func(route string) {
		if route != tasksPath {
			return
		}
		record, err := f.store.BeginInstancePower(store.InstancePowerIntent{InstancePowerBinding: f.adapter.binding(), Action: "start",
			OperationID: "operation-0", StepID: "step-0", Requester: "gsc@pve!controller"}, 0)
		if _, settleErr := f.store.SettleInstancePower(record, settledTaskEnded); errors.Join(err, settleErr) != nil {
			t.Error(errors.Join(err, settleErr))
		}
	}
	f.checkError(t, "start", capabilityStart, "the start request could not be saved; no request was sent", statusPath, tasksPath)
}

// TestCorruptTaskIDIsRefused: a saved task ID must name this guest and action.
func TestCorruptTaskIDIsRefused(t *testing.T) {
	for name, taskID := range map[string]string{"malformed": "XPID:pve01", "another guest": "UPID:pve01:00001A2B:0012D687:5F8A1B2C:qmstart:102:gsc@pve!controller:", "another action": stopUPID} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {lost}})
			f.outcome(t, capabilityStart)
			saved, err := f.store.GetInstancePower(powerProvider, "pve01/101")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.RecordInstancePowerTask(saved, taskID); err != nil {
				t.Fatal(err)
			}
			f.proxmox.takeCalls()
			f.checkError(t, "start", capabilityStart, "the saved power request of this Proxmox guest could not be read; no request was sent")
		})
	}
}

// TestRunningTaskIsNeverCalledMissing: while any task of the type runs, the
// list does not prove that this request is over.
func TestRunningTaskIsNeverCalledMissing(t *testing.T) {
	for name, sent := range map[string]reply{"task known": startSent, "reply lost": lost} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {sent}, startTask: {forbidden}})
			f.proxmox.set(tasksPath, taskListReply(), taskListReply(listed(humanStart, true)))
			f.outcome(t, capabilityStart)
			for range 3 {
				f.now = f.now.Add(unresolvedHold)
				f.outcome(t, capabilityStart)
			}
			if got := f.sent(startPath); got != 1 {
				t.Fatalf("requests = %d, want 1", got)
			}
		})
	}
}
