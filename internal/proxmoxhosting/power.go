package proxmoxhosting

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/proxmoxapi"
)

// unresolvedHold is how long after a lost reply the guest's old state says
// nothing about the request: a start or shutdown task may still be running.
// It is longer than the longest shutdown timeout the adapter accepts.
const unresolvedHold = 2 * maximumShutdownTimeout

// powerAction moves the guest from one state to another.
type powerAction struct {
	name     string
	from, to string
	send     func(a *Adapter, ctx context.Context, token []byte) (string, error)
}

var startAction = &powerAction{
	name: "start", from: stateStopped, to: stateActive,
	send: func(a *Adapter, ctx context.Context, token []byte) (string, error) {
		return a.client.StartVM(ctx, token, a.guest())
	},
}

// stopAction asks the guest OS to shut down. A guest that does not stop in
// time keeps running; the adapter never forces it off.
var stopAction = &powerAction{
	name: "stop", from: stateActive, to: stateStopped,
	send: func(a *Adapter, ctx context.Context, token []byte) (string, error) {
		return a.client.ShutdownVM(ctx, token, a.guest(), a.config.ShutdownTimeout)
	},
}

// pendingPower is a power request that was sent and is not settled. While it
// exists no other power request is sent. It lives in memory only: after a
// restart the controller's operation record and the protocol's
// inspect-before-retry rule protect the guest.
type pendingPower struct {
	action *powerAction
	// upid is empty when the reply was lost.
	upid   string
	sentAt time.Time
}

type powerOutput struct {
	InstanceRef          externalRef     `json:"instance_ref"`
	Outcome              adapter.Outcome `json:"outcome"`
	State                string          `json:"state"`
	ObservedAt           string          `json:"observed_at"`
	ProviderOperationRef *externalRef    `json:"provider_operation_ref,omitempty"`
	SafeDiagnostics      []string        `json:"safe_diagnostics,omitempty"`
}

// power sends at most one request. A guest already in the wanted state needs
// none, and only a guest in the action's starting state gets one.
func (a *Adapter) power(ctx context.Context, action *powerAction) (result, error) {
	if a.pending != nil {
		return a.resume(ctx, action)
	}
	state, err := a.readState(ctx)
	if err != nil {
		return result{}, err
	}
	if state == action.to {
		return a.completed(action, ""), nil
	}
	if state != action.from {
		return a.unknown("", "the guest is locked, paused or in an unrecognized state; no request was sent"), nil
	}
	return a.dispatch(ctx, action)
}

func (a *Adapter) dispatch(ctx context.Context, action *powerAction) (result, error) {
	var upid string
	var sendErr error
	sent, sentAt := false, a.now()
	err := a.withToken(func(token []byte) error {
		sent = true
		upid, sendErr = action.send(a, ctx, token)
		return nil
	})
	// An error from the resolver after send ran cannot undo the request.
	if err != nil && !sent {
		return result{}, errors.New("the Proxmox API token is unavailable; no request was sent")
	}
	if errors.Is(sendErr, proxmoxapi.ErrOutcomeUnknown) {
		a.pending = &pendingPower{action: action, sentAt: sentAt}
		return a.unknown("", "the reply to the "+action.name+" request was lost or unclear"), nil
	}
	if sendErr != nil {
		return result{}, errors.New("Proxmox did not accept the " + action.name + " request")
	}
	a.pending = &pendingPower{action: action, upid: upid, sentAt: sentAt}
	return a.follow(ctx)
}

// resume settles the earlier request instead of sending another one.
func (a *Adapter) resume(ctx context.Context, action *powerAction) (result, error) {
	if a.pending.action != action {
		return result{}, errors.New("an earlier " + a.pending.action.name + " of this Proxmox guest is unresolved; no request was sent")
	}
	if a.pending.upid != "" {
		return a.follow(ctx)
	}
	state, err := a.readState(ctx)
	if err != nil {
		return result{}, err
	}
	if state == action.to {
		a.pending = nil
		return a.completed(action, ""), nil
	}
	return a.unknown("", "an earlier "+action.name+" request is unresolved; inspect the guest before retrying"), nil
}

// resolvePending drops a request whose reply was lost once an inspection
// settles it: the guest reached the wanted state, or it is still in the old
// one after any task must have ended.
func (a *Adapter) resolvePending(state string) {
	if a.pending == nil || a.pending.upid != "" {
		return
	}
	expired := a.now().Sub(a.pending.sentAt) >= unresolvedHold
	if state == a.pending.action.to || (expired && state == a.pending.action.from) {
		a.pending = nil
	}
}

// follow waits for the pending task and confirms its effect on the guest. A
// task that is still running, or cannot be read, stays pending.
func (a *Adapter) follow(ctx context.Context) (result, error) {
	action, upid := a.pending.action, a.pending.upid
	status, err := a.waitForTask(ctx, upid)
	if err != nil {
		return a.powerResult(adapter.OutcomeAccepted, action.from, upid, "the Proxmox task has not been seen to finish"), nil
	}
	if status.ID != strconv.Itoa(a.config.VMID) {
		a.pending.upid = ""
		return a.unknown("", "Proxmox returned a task for a different guest"), nil
	}
	a.pending = nil
	state, err := a.readState(ctx)
	if err != nil {
		return a.unknown(upid, "the Proxmox task finished but the guest could not be read"), nil
	}
	if state != action.to {
		return a.unknown(upid, "the Proxmox task finished but the guest did not reach the requested state"), nil
	}
	return a.completed(action, upid), nil
}

func (a *Adapter) waitForTask(ctx context.Context, upid string) (proxmoxapi.TaskStatus, error) {
	waitContext, cancel := context.WithTimeout(ctx, a.config.TaskWait)
	defer cancel()
	var status proxmoxapi.TaskStatus
	err := a.withToken(func(token []byte) error {
		var waitErr error
		status, waitErr = a.client.WaitForTask(waitContext, token, upid, a.config.PollInterval)
		return waitErr
	})
	return status, err
}

func (a *Adapter) completed(action *powerAction, upid string) result {
	return a.powerResult(adapter.OutcomeCompleted, action.to, upid)
}

func (a *Adapter) unknown(upid, diagnostic string) result {
	return a.powerResult(adapter.OutcomeUnknown, stateUnknown, upid, diagnostic)
}

func (a *Adapter) powerResult(outcome adapter.Outcome, state, upid string, diagnostics ...string) result {
	var task *externalRef
	if upid != "" {
		ref := a.ref(taskResourceKind, upid)
		task = &ref
	}
	return result{outcome: outcome, reference: task, output: powerOutput{
		InstanceRef: a.ref(resourceKind, a.config.externalID()), Outcome: outcome, State: state,
		ObservedAt: a.observedAt(), ProviderOperationRef: task, SafeDiagnostics: diagnostics,
	}}
}
