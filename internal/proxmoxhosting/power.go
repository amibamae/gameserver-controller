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
	taskType string
	from, to string
	send     func(a *Adapter, ctx context.Context, token []byte) (string, error)
}

var startAction = &powerAction{
	name: "start", taskType: proxmoxapi.TaskTypeStart, from: stateStopped, to: stateActive,
	send: func(a *Adapter, ctx context.Context, token []byte) (string, error) {
		return a.client.StartVM(ctx, token, a.guest())
	},
}

// stopAction asks the guest OS to shut down. A guest that does not stop in
// time keeps running; the adapter never forces it off.
var stopAction = &powerAction{
	name: "stop", taskType: proxmoxapi.TaskTypeShutdown, from: stateActive, to: stateStopped,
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

// origin is the durable operation step that asked for a power request.
type origin struct {
	operationID, stepID string
}

// power sends at most one request, and none while an earlier one is pending.
func (a *Adapter) power(ctx context.Context, action *powerAction, by origin) (result, error) {
	earlier := a.pending
	if earlier == nil {
		return a.act(ctx, action, by)
	}
	seen := a.settle(ctx, earlier.action == action)
	if earlier.action != action && a.pending != nil {
		return result{}, errors.New("an earlier " + earlier.action.name + " of this Proxmox guest is unresolved; no request was sent")
	}
	if earlier.action == action && (a.pending != nil || seen.state == action.to) {
		return a.report(earlier, seen), nil
	}
	return a.act(ctx, action, by)
}

// act reads the guest and sends the request if it is needed. A guest already
// in the wanted state needs none, and only a guest in the action's starting
// state gets one. The HA manager would only queue the change, so a guest it
// controls gets none either.
func (a *Adapter) act(ctx context.Context, action *powerAction, by origin) (result, error) {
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
	return a.dispatch(ctx, action, by)
}

// dispatch saves the request, sends it once, and follows its task. After the
// save, only evidence from Proxmox allows another request, even if this
// process ends at any point.
func (a *Adapter) dispatch(ctx context.Context, action *powerAction, by origin) (result, error) {
	intent, err := a.prepare(ctx, action, by)
	if err != nil {
		return result{}, err
	}
	record, err := a.powers.BeginInstancePower(intent, a.latest)
	if err != nil {
		return result{}, errors.New("the " + action.name + " request could not be saved; no request was sent")
	}
	request := &pendingPower{action: action, record: record}
	a.pending, a.seen = request, evidence{generation: record.Generation}
	upid, err := a.send(ctx, request)
	if errors.Is(err, proxmoxapi.ErrOutcomeUnknown) {
		return a.unknown("", "the reply to the "+action.name+" request was lost or unclear"), nil
	}
	if err != nil {
		return result{}, a.notAccepted(err)
	}
	if request.record, err = a.powers.RecordInstancePowerTask(record, upid); err != nil {
		request.record = record
		return a.unknown(upid, "the "+action.name+" request was sent, but its task ID could not be saved"), nil
	}
	return a.report(request, a.settle(ctx, true)), nil
}

// send makes the one request, with the same token identity it was saved with:
// a task of another identity could not be recognized later. Its error is safe
// to show.
func (a *Adapter) send(ctx context.Context, request *pendingPower) (string, error) {
	var upid string
	var sendErr error
	sent := false
	err := a.withToken(func(token []byte) error {
		if user, err := proxmoxapi.TokenUser(token); err != nil || user != request.record.Requester {
			return errors.New("the token changed")
		}
		sent = true
		upid, sendErr = request.action.send(a, ctx, token)
		return nil
	})
	// An error from the resolver after send ran cannot undo the request.
	if err != nil && !sent {
		return "", errors.New("the Proxmox API token is unavailable or has changed; no request was sent")
	}
	if sendErr != nil && !errors.Is(sendErr, proxmoxapi.ErrOutcomeUnknown) {
		return "", errors.New("Proxmox did not accept the " + request.action.name + " request")
	}
	return upid, sendErr
}

// notAccepted settles a request that certainly had no effect. If that cannot
// be saved, the request stays pending until Proxmox's task list clears it.
func (a *Adapter) notAccepted(cause error) error {
	if err := a.release(settledNotAccepted); err != nil {
		return errors.New(cause.Error() + ", but that could not be saved")
	}
	return cause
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
