package proxmoxhosting

import (
	"context"
	"errors"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/proxmoxapi"
)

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

type powerOutput struct {
	InstanceRef          externalRef     `json:"instance_ref"`
	Outcome              adapter.Outcome `json:"outcome"`
	State                string          `json:"state"`
	ObservedAt           string          `json:"observed_at"`
	ProviderOperationRef *externalRef    `json:"provider_operation_ref,omitempty"`
	SafeDiagnostics      []string        `json:"safe_diagnostics,omitempty"`
}

// power sends at most one request, and none while an earlier one is pending.
func (a *Adapter) power(ctx context.Context, action *powerAction) (result, error) {
	earlier := a.pending
	if earlier == nil {
		return a.act(ctx, action)
	}
	seen := a.settle(ctx, earlier.action == action)
	if earlier.action != action && a.pending != nil {
		return result{}, errors.New("an earlier " + earlier.action.name + " of this Proxmox guest is unresolved; no request was sent")
	}
	if earlier.action == action && (a.pending != nil || seen.state == action.to) {
		return a.report(earlier, seen), nil
	}
	return a.act(ctx, action)
}

// act reads the guest and sends the request if it is needed. A guest already
// in the wanted state needs none, and only a guest in the action's starting
// state gets one. The HA manager would only queue the change, so a guest it
// controls gets none either.
func (a *Adapter) act(ctx context.Context, action *powerAction) (result, error) {
	guest, err := a.readGuest(ctx)
	if err != nil {
		return result{}, err
	}
	state := guestState(guest)
	if state == action.to {
		return a.completed(action, ""), nil
	}
	if state != action.from {
		return a.unknown("", "the guest is locked, paused or in an unrecognized state; no request was sent"), nil
	}
	if guest.HA.Managed != 0 {
		return result{}, errors.New("the Proxmox guest is managed by high availability, which this adapter does not support; no request was sent")
	}
	return a.dispatch(ctx, action)
}

func (a *Adapter) dispatch(ctx context.Context, action *powerAction) (result, error) {
	var upid string
	var sendErr error
	sent := false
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
		a.pending = &pendingPower{action: action, lastActive: a.now()}
		return a.unknown("", "the reply to the "+action.name+" request was lost or unclear"), nil
	}
	if sendErr != nil {
		return result{}, errors.New("Proxmox did not accept the " + action.name + " request")
	}
	request := &pendingPower{action: action, upid: upid, lastActive: a.now()}
	a.pending = request
	return a.report(request, a.settle(ctx, true)), nil
}

func (a *Adapter) completed(action *powerAction, upid string) result {
	return a.powerResult(adapter.OutcomeCompleted, action.to, upid)
}

func (a *Adapter) unknown(upid, diagnostic string) result {
	return a.powerResult(adapter.OutcomeUnknown, stateUnknown, upid, diagnostic)
}

func (a *Adapter) powerResult(outcome adapter.Outcome, state, upid string, diagnostics ...string) result {
	task := a.taskRef(upid)
	return result{outcome: outcome, reference: task, output: powerOutput{
		InstanceRef: a.ref(resourceKind, a.config.externalID()), Outcome: outcome, State: state,
		ObservedAt: a.observedAt(), ProviderOperationRef: task, SafeDiagnostics: diagnostics,
	}}
}

// taskRef is nil when the task's ID is not known.
func (a *Adapter) taskRef(upid string) *externalRef {
	if upid == "" {
		return nil
	}
	ref := a.ref(taskResourceKind, upid)
	return &ref
}
