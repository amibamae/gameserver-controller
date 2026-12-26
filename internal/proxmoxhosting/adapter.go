// Package proxmoxhosting is a hosting adapter for one enrolled Proxmox VE
// guest. It inspects, starts and gracefully shuts down that guest through
// internal/proxmoxapi, and follows the asynchronous task (UPID) each power
// request returns.
//
// Status: library only. The runtime does not register it, no configuration
// selects it, and it has been tested only against scripted HTTPS responses,
// never against a live Proxmox host. It cannot create, reboot, hard-stop or
// destroy a guest.
package proxmoxhosting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/proxmoxapi"
)

const (
	contractVersion       = "hosting.v1-draft"
	implementationVersion = "0.2.0"
	capabilityVersion     = "1"
	resourceKind          = "instance"
	powerProvider         = "proxmox-ve"
	taskResourceKind      = "task"

	capabilityInspect = "hosting.instance.inspect"
	capabilityStart   = "hosting.instance.start"
	capabilityStop    = "hosting.instance.stop"

	maximumShutdownTimeout = 5 * time.Minute
	maximumTaskWait        = 5 * time.Minute
)

// Config enrolls exactly one guest. The adapter refuses every other target.
type Config struct {
	AdapterID     string
	EnvironmentID string
	// APITokenRef is the systemd credential holding a Proxmox API token.
	APITokenRef string
	Node        string
	VMID        int
	// VMName must match the guest's name. A VMID can be reused after its
	// guest is deleted, so the number alone does not prove identity.
	VMName string
	// ShutdownTimeout is how long the guest OS gets to shut down.
	ShutdownTimeout time.Duration
	// TaskWait bounds how long one call follows a task before it returns
	// "accepted"; PollInterval is the time between task reads.
	TaskWait     time.Duration
	PollInterval time.Duration
}

func (c Config) validate() error {
	if c.AdapterID == "" || c.EnvironmentID == "" || c.APITokenRef == "" {
		return errors.New("Proxmox hosting adapter needs an adapter ID, environment ID, and API token reference")
	}
	if c.Node == "" || c.VMID <= 0 || c.VMName == "" {
		return errors.New("Proxmox hosting adapter needs the enrolled guest's node, VMID, and name")
	}
	return c.validateTimes()
}

func (c Config) validateTimes() error {
	if c.ShutdownTimeout < time.Second || c.ShutdownTimeout > maximumShutdownTimeout {
		return errors.New("Proxmox hosting shutdown timeout must be between 1 second and 5 minutes")
	}
	if c.TaskWait <= 0 || c.TaskWait > maximumTaskWait || c.PollInterval <= 0 {
		return errors.New("Proxmox hosting task wait must be positive and at most 5 minutes, with a positive poll interval")
	}
	return nil
}

// externalID is the only instance ID this adapter accepts, for example
// "pve01/101".
func (c Config) externalID() string {
	return c.Node + "/" + strconv.Itoa(c.VMID)
}

// CredentialResolver lends a credential's bytes to use and clears them after.
type CredentialResolver interface {
	WithCredential(reference string, use func([]byte) error) error
}

// Adapter implements adapter.Implementation for one Proxmox VE guest.
type Adapter struct {
	config          Config
	protocolVersion string
	credentials     CredentialResolver
	client          *proxmoxapi.Client
	powers          PowerStore
	now             func() time.Time

	// turn holds one token. A call owns it while it reads or changes the
	// guest, so power requests never overlap. It guards pending, which is
	// reloaded from powers by every call, latest and seen. latest is the
	// generation of the last saved request, or zero.
	turn    chan struct{}
	pending *pendingPower
	latest  uint64
	seen    evidence
}

// New builds an adapter for the guest that config enrolls.
func New(config Config, protocolVersion string, credentials CredentialResolver, client *proxmoxapi.Client, powers PowerStore) (*Adapter, error) {
	if err := config.validate(); err != nil {
		return nil, err
	}
	if protocolVersion == "" || credentials == nil || client == nil {
		return nil, errors.New("Proxmox hosting adapter needs a protocol version, a credential resolver, and an API client")
	}
	if powers == nil {
		return nil, errors.New("Proxmox hosting adapter needs a durable store for its power requests")
	}
	return &Adapter{
		config: config, protocolVersion: protocolVersion, credentials: credentials,
		client: client, powers: powers, now: time.Now, turn: make(chan struct{}, 1),
	}, nil
}

// Descriptor reports the three capabilities this adapter implements.
func (a *Adapter) Descriptor() adapter.Descriptor {
	capability := func(name, schema string, mutating bool) adapter.Capability {
		return adapter.Capability{
			Name: name, Version: capabilityVersion, Mutating: mutating,
			InputSchemaURI:      "urn:gameserver-controller:" + a.protocolVersion + ":hosting:" + schema + "-input",
			OutputSchemaURI:     "urn:gameserver-controller:" + a.protocolVersion + ":hosting:" + schema + "-output",
			RequiredPermissions: []string{name},
		}
	}
	return adapter.Descriptor{
		AdapterID: a.config.AdapterID, Category: adapter.CategoryHosting, DisplayName: "Proxmox VE hosting (one enrolled guest)",
		ImplementationVersion: implementationVersion, ProtocolVersions: []string{a.protocolVersion},
		ContractVersions:    []string{contractVersion},
		RequiredPermissions: []string{capabilityInspect, capabilityStart, capabilityStop},
		Capabilities: []adapter.Capability{
			capability(capabilityInspect, "instance-inspect", false),
			capability(capabilityStart, "instance-start", true),
			capability(capabilityStop, "instance-stop", true),
		},
		Constraints: map[string]any{"hosting_provider": "Proxmox VE", "enrolled_guests": 1},
	}
}

// result is a capability output with the outcome its envelope repeats.
type result struct {
	outcome   adapter.Outcome
	reference *externalRef
	output    any
}

// Invoke runs one capability against the enrolled guest.
func (a *Adapter) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	if ctx == nil || a == nil {
		return adapter.InvokeResponse{}, errors.New("Proxmox hosting adapter and invocation context are required")
	}
	if !authorizedToken(request.Params.RequestContext.SecretRefs, a.config.APITokenRef) {
		return adapter.InvokeResponse{}, errors.New("the Proxmox API token reference is not authorized for this invocation")
	}
	by := origin{operationID: request.Params.RequestContext.OperationID, stepID: request.Params.RequestContext.StepID}
	handler, ok := map[string]func(context.Context) (result, error){
		capabilityInspect: a.inspect,
		capabilityStart:   func(ctx context.Context) (result, error) { return a.power(ctx, startAction, by) },
		capabilityStop:    func(ctx context.Context) (result, error) { return a.power(ctx, stopAction, by) },
	}[request.Params.Capability]
	if !ok {
		return adapter.InvokeResponse{}, errors.New("unsupported Proxmox hosting capability")
	}
	if err := a.checkTarget(request.Params.Input); err != nil {
		return adapter.InvokeResponse{}, err
	}
	if err := a.takeTurn(ctx); err != nil {
		return adapter.InvokeResponse{}, err
	}
	defer func() { <-a.turn }()
	if err := a.loadPending(); err != nil {
		return adapter.InvokeResponse{}, err
	}
	outcome, err := handler(ctx)
	if err != nil {
		return adapter.InvokeResponse{}, err
	}
	return a.respond(request.ID, outcome)
}

func (a *Adapter) takeTurn(ctx context.Context) error {
	select {
	case a.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return errors.New("another call to this Proxmox guest is still running; nothing was sent")
	}
}

func (a *Adapter) respond(id string, from result) (adapter.InvokeResponse, error) {
	response := adapter.InvokeResponse{JSONRPC: "2.0", ID: id, Result: adapter.InvokeResult{
		Outcome: from.outcome, ObservedAt: a.now().UTC(),
	}}
	var err error
	if response.Result.Output, err = json.Marshal(from.output); err != nil {
		return adapter.InvokeResponse{}, errors.New("could not encode Proxmox hosting result")
	}
	if from.reference == nil {
		return response, nil
	}
	if response.Result.ExternalOperationRef, err = json.Marshal(from.reference); err != nil {
		return adapter.InvokeResponse{}, errors.New("could not encode Proxmox task reference")
	}
	return response, nil
}

func authorizedToken(refs []adapter.SecretReference, reference string) bool {
	for _, ref := range refs {
		if ref.SecretRef == reference {
			return true
		}
	}
	return false
}

// decodeStrict rejects unknown fields and trailing data, as the input
// schemas do.
func decodeStrict(input json.RawMessage, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.More() {
		return errors.New("trailing data after input")
	}
	return nil
}
