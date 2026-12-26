package proxmoxhosting

import (
	"context"
	"errors"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/proxmoxapi"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// unresolvedHold is how long the guest must stay in its old state after its
// request's task is first seen to be over, or missing, before another request
// may be sent. It covers a request still on its way to Proxmox and a guest
// that shuts down after its task gave up. It never releases a request by
// itself: every release also needs Proxmox's answer about the task.
const unresolvedHold = 2 * maximumShutdownTimeout

// Why a request can have no further effect.
const (
	settledReached     = "reached"
	settledTaskEnded   = "task_ended"
	settledNeverSeen   = "task_never_seen"
	settledNotAccepted = "not_accepted"
)

// PowerStore durably keeps the guest's latest power request.
type PowerStore interface {
	BeginInstancePower(intent store.InstancePowerIntent, after uint64) (store.InstancePowerRecord, error)
	GetInstancePower(provider, instanceID string) (store.InstancePowerRecord, error)
	RecordInstancePowerTask(current store.InstancePowerRecord, taskID string) (store.InstancePowerRecord, error)
	SettleInstancePower(current store.InstancePowerRecord, reason string) (store.InstancePowerRecord, error)
}

// pendingPower is a saved power request that is not settled. While it exists
// no other power request is sent.
type pendingPower struct {
	action *powerAction
	record store.InstancePowerRecord
}

// evidence is what this process has seen about one request. It is not saved:
// after a restart the hold starts again, so a clock change or a long outage
// cannot shorten it.
type evidence struct {
	generation uint64
	// overSince is the first look at which the task was over or missing. It
	// is zero while the task may be running.
	overSince time.Time
	// reached is set once the guest was seen in the requested state while
	// this request's task was known.
	reached bool
}

// observation is what settle learned. err means the guest could not be read;
// unsaved means the request is over but the store could not record it.
type observation struct {
	task    int
	state   string
	err     error
	unsaved bool
}

// binding is the exact target and identity every request is saved with.
func (a *Adapter) binding() store.InstancePowerBinding {
	return store.InstancePowerBinding{
		Provider: powerProvider, InstanceID: a.config.externalID(), Endpoint: a.client.Endpoint(),
		InstanceName: a.config.VMName, AdapterID: a.config.AdapterID, EnvironmentID: a.config.EnvironmentID,
	}
}

var errUnreadableRecord = errors.New("the saved power request of this Proxmox guest could not be read; no request was sent")

// loadPending reads the saved request at the start of every call, so a new
// process sees exactly what the last one left. A request saved for another
// binding is refused, because this adapter cannot tell what it did.
func (a *Adapter) loadPending() error {
	a.pending, a.latest = nil, 0
	record, err := a.powers.GetInstancePower(powerProvider, a.config.externalID())
	if errors.Is(err, store.ErrInstancePowerNotFound) {
		return nil
	}
	if err != nil {
		return errUnreadableRecord
	}
	a.latest = record.Generation
	if record.State != store.InstancePowerPending {
		return nil
	}
	action := map[string]*powerAction{startAction.name: startAction, stopAction.name: stopAction}[record.Action]
	if action == nil || record.InstancePowerBinding != a.binding() {
		return errors.New("an unresolved power request was saved for another adapter, environment, endpoint or name of this Proxmox guest; no request was sent")
	}
	if record.TaskID != "" && !proxmoxapi.IsGuestTask(record.TaskID, a.guest(), action.taskType) {
		return errUnreadableRecord
	}
	a.pending = &pendingPower{action: action, record: record}
	if a.seen.generation != record.Generation {
		a.seen = evidence{generation: record.Generation}
	}
	return nil
}

// settle looks at the pending request's task and then at the guest, and drops
// the request once both show it is over. With wait it follows the task for up
// to the configured task wait.
func (a *Adapter) settle(ctx context.Context, wait bool) observation {
	seen := observation{task: a.checkTask(ctx, wait)}
	a.noteTask(seen.task)
	seen.state, seen.err = a.readState(ctx)
	if seen.err != nil {
		return seen
	}
	a.noteState(seen.state)
	if reason := a.settledReason(seen); reason != "" {
		seen.unsaved = a.release(reason) != nil
	}
	return seen
}

// noteTask keeps the start of the hold. A look that learned nothing neither
// starts nor restarts it.
func (a *Adapter) noteTask(task int) {
	switch {
	case task == taskRunning:
		a.seen.overSince = time.Time{}
	case taskOver(task) && a.seen.overSince.IsZero():
		a.seen.overSince = a.now()
	}
}

// noteState remembers that a known task's request reached its state.
func (a *Adapter) noteState(state string) {
	if a.pending.record.TaskID != "" && state == a.pending.action.to {
		a.seen.reached = true
	}
}

// settledReason says why the pending request can have no further effect, or
// "" while it still may. Every release needs Proxmox's answer, in this look,
// that the task is over. The guest's state alone proves nothing: someone else
// may have changed it while this request is still on its way.
func (a *Adapter) settledReason(seen observation) string {
	action, known := a.pending.action, a.pending.record.TaskID != ""
	switch {
	case !taskOver(seen.task):
		return ""
	case seen.state != action.from && seen.state != action.to:
		return ""
	case known && a.seen.reached:
		return settledReached
	case a.now().Sub(a.seen.overSince) < unresolvedHold:
		return ""
	case known:
		return settledTaskEnded
	}
	return settledNeverSeen
}

// release records that the pending request is over. If that fails the request
// stays pending.
func (a *Adapter) release(reason string) error {
	if _, err := a.powers.SettleInstancePower(a.pending.record, reason); err != nil {
		return err
	}
	a.pending = nil
	return nil
}

// report describes a request that was sent. Only a task seen running during
// this call, on a guest seen in its old state, is "accepted".
func (a *Adapter) report(request *pendingPower, seen observation) result {
	action, upid := request.action, request.record.TaskID
	switch {
	case seen.state == action.to:
		return a.completed(action, upid)
	case seen.task == taskRunning && seen.state == action.from:
		return a.powerResult(adapter.OutcomeAccepted, action.from, upid, "the Proxmox task is still running")
	}
	return a.unknown(upid, unsettledReason(request, seen))
}

func unsettledReason(request *pendingPower, seen observation) string {
	switch {
	case seen.err != nil:
		return "the " + request.action.name + " request is unresolved and the guest could not be read"
	case seen.unsaved:
		return "the " + request.action.name + " request is over, but that could not be saved"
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
