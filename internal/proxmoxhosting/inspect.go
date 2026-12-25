package proxmoxhosting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/proxmoxapi"
)

// The protocol instance states this adapter reports.
const (
	stateActive  = "active"
	stateStopped = "stopped"
	stateUnknown = "unknown"
)

// externalRef is the protocol's external-resource-ref.
type externalRef struct {
	AdapterID     string `json:"adapter_id"`
	EnvironmentID string `json:"environment_id"`
	ResourceKind  string `json:"resource_kind"`
	ExternalID    string `json:"external_id"`
}

type inspectOutput struct {
	InstanceRef          externalRef  `json:"instance_ref"`
	State                string       `json:"state"`
	ObservedAt           string       `json:"observed_at"`
	ProviderOperationRef *externalRef `json:"provider_operation_ref,omitempty"`
	SafeDiagnostics      []string     `json:"safe_diagnostics,omitempty"`
}

func (a *Adapter) ref(kind, id string) externalRef {
	return externalRef{AdapterID: a.config.AdapterID, EnvironmentID: a.config.EnvironmentID, ResourceKind: kind, ExternalID: id}
}

// checkTarget accepts only the enrolled guest's exact reference. The ID is
// compared, never parsed, so no other text can resolve to the guest.
func (a *Adapter) checkTarget(input json.RawMessage) error {
	var request struct {
		InstanceRef externalRef `json:"instance_ref"`
	}
	if err := decodeStrict(input, &request); err != nil {
		return errors.New("invalid Proxmox instance input")
	}
	if request.InstanceRef != a.ref(resourceKind, a.config.externalID()) {
		return errors.New("instance reference is not the Proxmox guest enrolled for this adapter and environment")
	}
	return nil
}

// inspect reads the guest. Every failed read is an error: a guest that could
// not be read is never reported as stopped or gone. It also settles a pending
// power request, and says so while one remains.
func (a *Adapter) inspect(ctx context.Context) (result, error) {
	state, err := a.inspectState(ctx)
	if err != nil {
		return result{}, err
	}
	output := inspectOutput{InstanceRef: a.ref(resourceKind, a.config.externalID()), State: state, ObservedAt: a.observedAt()}
	if a.pending != nil {
		output.ProviderOperationRef = a.taskRef(a.pending.record.TaskID)
		output.SafeDiagnostics = []string{unresolvedDiagnostic(a.pending)}
	}
	return result{outcome: adapter.OutcomeCompleted, output: output}, nil
}

func (a *Adapter) inspectState(ctx context.Context) (string, error) {
	if a.pending == nil {
		return a.readState(ctx)
	}
	seen := a.settle(ctx, false)
	return seen.state, seen.err
}

func (a *Adapter) guest() proxmoxapi.GuestRef {
	return proxmoxapi.GuestRef{Node: a.config.Node, VMID: a.config.VMID}
}

// readState returns the enrolled guest's state after checking its name.
func (a *Adapter) readState(ctx context.Context) (string, error) {
	vm, err := a.readGuest(ctx)
	if err != nil {
		return "", err
	}
	return guestState(vm), nil
}

func (a *Adapter) readGuest(ctx context.Context) (proxmoxapi.VM, error) {
	var vm proxmoxapi.VM
	err := a.withToken(func(token []byte) error {
		var readErr error
		vm, readErr = a.client.VMStatus(ctx, token, a.guest())
		return readErr
	})
	if err != nil {
		return proxmoxapi.VM{}, errors.New("Proxmox guest inspection failed; the guest state is unknown")
	}
	if vm.Name != a.config.VMName {
		return proxmoxapi.VM{}, errors.New("the Proxmox guest's name does not match the enrolled guest")
	}
	return vm, nil
}

// guestState maps a guest's status. A locked guest is busy with a backup,
// migration or similar job, and a paused one is neither running nor stopped;
// both stay unknown, as does any value Proxmox may add later.
func guestState(vm proxmoxapi.VM) string {
	switch {
	case vm.Lock != "":
		return stateUnknown
	case vm.Status == "stopped":
		return stateStopped
	case vm.Status == "running" && vm.QMPStatus == "running":
		return stateActive
	}
	return stateUnknown
}

// withToken lends the API token for the duration of one call.
func (a *Adapter) withToken(use func(token []byte) error) error {
	return a.credentials.WithCredential(a.config.APITokenRef, func(token []byte) error {
		return use(bytes.TrimSpace(token))
	})
}

func (a *Adapter) observedAt() string {
	return a.now().UTC().Format("2006-01-02T15:04:05.999999999Z07:00")
}
