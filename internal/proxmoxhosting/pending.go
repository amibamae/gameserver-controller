package proxmoxhosting

import (
	"context"
	"strconv"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/proxmoxapi"
)

// unresolvedHold is how long after a request was last known to be active the
// guest's old state says nothing about it: its task may still be running. It
// is twice the longest shutdown timeout the adapter accepts. Proxmox gives an
// ordinary guest about 30 seconds to start, but a guest with very large
// memory or PCI passthrough can take longer than this hold.
const unresolvedHold = 2 * maximumShutdownTimeout

// pendingPower is a power request that was sent and is not settled. While it
// exists no other power request is sent. It lives in memory only, so a
// restart forgets it; README.md states what that means for a retry.
type pendingPower struct {
	action *powerAction
	// upid is empty when the reply was lost.
	upid string
	// lastActive starts the hold: when the request was sent or, if its task
	// is known, the first look at which that task was not running.
	lastActive time.Time
	// idle is set from that look until the task is seen running again.
	idle bool
}

// What one look at the pending request's task showed.
const (
	taskUnknown = iota
	taskRunning
	taskFailed
	taskSucceeded
)

// observation is what settle learned. err means the guest could not be read.
type observation struct {
	task  int
	state string
	err   error
}

// settle looks at the pending request's task and then at the guest, and drops
// the request once the guest shows it is over. With wait it follows the task
// for up to the configured task wait.
func (a *Adapter) settle(ctx context.Context, wait bool) observation {
	seen := observation{task: a.checkTask(ctx, wait)}
	a.pending.noteTask(seen.task, a.now())
	seen.state, seen.err = a.readState(ctx)
	if seen.err == nil {
		a.settleWith(seen)
	}
	return seen
}

// noteTask moves the hold's start. A known task that was running at the last
// look may have run until this one, so the hold never starts earlier.
func (p *pendingPower) noteTask(task int, now time.Time) {
	if p.upid == "" || (p.idle && task != taskRunning) {
		return
	}
	p.idle = task != taskRunning
	p.lastActive = now
}

// settleWith drops the pending request if the guest reached the wanted state,
// or is still in the old one after the hold, but never while its task runs. A
// finished task alone does not settle it: a guest can still shut down after
// its shutdown task timed out.
func (a *Adapter) settleWith(seen observation) {
	if seen.task == taskRunning {
		return
	}
	expired := a.now().Sub(a.pending.lastActive) >= unresolvedHold
	if seen.state == a.pending.action.to || (expired && seen.state == a.pending.action.from) {
		a.pending = nil
	}
}

// checkTask reads the pending request's task, if its ID is known.
func (a *Adapter) checkTask(ctx context.Context, wait bool) int {
	upid := a.pending.upid
	if upid == "" {
		return taskUnknown
	}
	var status proxmoxapi.TaskStatus
	// A failed read leaves the last status that was read, if any.
	_ = a.withToken(func(token []byte) error {
		var err error
		if wait {
			status, err = a.waitForTask(ctx, token, upid)
		} else {
			status, err = a.client.TaskStatus(ctx, token, upid)
		}
		return err
	})
	if status.ID != strconv.Itoa(a.config.VMID) {
		return taskUnknown
	}
	return taskState(status)
}

func (a *Adapter) waitForTask(ctx context.Context, token []byte, upid string) (proxmoxapi.TaskStatus, error) {
	waitContext, cancel := context.WithTimeout(ctx, a.config.TaskWait)
	defer cancel()
	return a.client.WaitForTask(waitContext, token, upid, a.config.PollInterval)
}

func taskState(status proxmoxapi.TaskStatus) int {
	switch {
	case status.Succeeded():
		return taskSucceeded
	case status.Finished():
		return taskFailed
	case status.Status == "running":
		return taskRunning
	}
	return taskUnknown
}

// report describes a request that was sent. Only a task seen running during
// this call, on a guest seen in its old state, is "accepted".
func (a *Adapter) report(request *pendingPower, seen observation) result {
	action := request.action
	switch {
	case seen.state == action.to:
		return a.completed(action, request.upid)
	case seen.task == taskRunning && seen.state == action.from:
		return a.powerResult(adapter.OutcomeAccepted, action.from, request.upid, "the Proxmox task is still running")
	}
	return a.unknown(request.upid, unsettledReason(request, seen))
}

func unsettledReason(request *pendingPower, seen observation) string {
	switch {
	case seen.err != nil:
		return "the " + request.action.name + " request is unresolved and the guest could not be read"
	case seen.task == taskFailed:
		return "the Proxmox task failed and the guest did not reach the requested state"
	case seen.task == taskSucceeded:
		return "the Proxmox task finished but the guest did not reach the requested state"
	}
	return unresolvedDiagnostic(request)
}

func unresolvedDiagnostic(request *pendingPower) string {
	return "an earlier " + request.action.name + " request is unresolved; the guest's state may still change"
}
