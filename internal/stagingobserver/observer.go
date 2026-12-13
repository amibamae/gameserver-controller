// Package stagingobserver exposes read-only adapter observations for one
// preconfigured staging guest.
package stagingobserver

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

const (
	maxObservationTime = 15 * time.Second
	maxInputBytes      = 16 * 1024
	supportedProtocol  = "1.0.0"
)

var errObservationExpired = errors.New("staging observer invocation expired or was canceled")

type capability struct {
	adapterID  string
	category   adapter.Category
	title      string
	name       string
	version    string
	schemaStem string
	permission string
}

type observer struct {
	pins       Pins
	capability capability
	input      map[string]any
	observe    func(context.Context) (map[string]any, error)
}

func (o *observer) Descriptor() adapter.Descriptor {
	c := o.capability
	schema := "urn:gameserver-controller:" + supportedProtocol + ":" + c.schemaStem
	return adapter.Descriptor{
		AdapterID:             c.adapterID,
		Category:              c.category,
		DisplayName:           c.title,
		ImplementationVersion: "0.1.0",
		ProtocolVersions:      []string{supportedProtocol},
		ContractVersions:      []string{c.version},
		RequiredPermissions:   []string{c.permission},
		Capabilities: []adapter.Capability{{
			Name:                c.name,
			Version:             c.version,
			InputSchemaURI:      schema + "-input",
			OutputSchemaURI:     schema + "-output",
			RequiredPermissions: []string{c.permission},
		}},
	}
}

func (o *observer) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	if err := o.checkRequest(request); err != nil {
		return adapter.InvokeResponse{}, err
	}
	scope := request.Params.RequestContext
	if observationExpired(ctx, scope.Deadline) {
		return adapter.InvokeResponse{}, errObservationExpired
	}
	bounded, cancel := context.WithTimeout(ctx, maxObservationTime)
	defer cancel()
	call, finish := context.WithDeadline(bounded, scope.Deadline)
	defer finish()

	deadline, _ := call.Deadline() // Both context constructors supply a deadline.
	if observationExpired(call, deadline) {
		return adapter.InvokeResponse{}, errObservationExpired
	}
	evidence, err := o.observe(call)
	if err != nil {
		return adapter.InvokeResponse{}, err
	}
	observed := time.Now().UTC()
	if call.Err() != nil || !observed.Before(deadline) {
		return adapter.InvokeResponse{}, errObservationExpired
	}
	return completedObservation(request.ID, o.input, evidence, observed)
}

func observationExpired(ctx context.Context, deadline time.Time) bool {
	return ctx == nil || ctx.Err() != nil || !time.Now().Before(deadline)
}

func (o *observer) checkRequest(request adapter.InvokeRequest) error {
	params := request.Params
	if params.Capability != o.capability.name {
		return adapter.ErrUnsupportedCapability
	}
	if params.ProtocolVersion != supportedProtocol {
		return errors.New("unsupported staging observer protocol version")
	}
	if !validRequestEnvelope(request) {
		return errors.New("invalid staging observer request envelope")
	}
	if !o.matchesScope(params.RequestContext) {
		return errors.New("staging observer request context does not match the configured scope")
	}
	if !matchesInput(params.Input, o.input) {
		return errors.New("staging observer input does not match the configured target")
	}
	return nil
}

func validRequestEnvelope(request adapter.InvokeRequest) bool {
	scope := request.Params.RequestContext
	return request.JSONRPC == "2.0" && request.Method == "adapter.invoke" &&
		request.ID == scope.RequestID && validIdentity(request.ID, 200)
}

func (o *observer) matchesScope(scope adapter.RequestContext) bool {
	return scope.ServerID == o.pins.ServerID && scope.EnvironmentID == o.pins.EnvironmentID &&
		validIdentity(scope.CorrelationID, 200) && detachedRead(scope)
}

func detachedRead(scope adapter.RequestContext) bool {
	return len(scope.SecretRefs) == 0 && len(scope.StreamTransfers) == 0 &&
		noOperation(scope)
}

func noOperation(scope adapter.RequestContext) bool {
	return scope.OperationID == "" && scope.StepID == "" && scope.IdempotencyKey == ""
}

func matchesInput(data json.RawMessage, expected map[string]any) bool {
	if len(data) > maxInputBytes {
		return false
	}
	// The process transport validates the envelope and treats input as an opaque
	// object. Compare exact case-sensitive keys and values here, rejecting
	// duplicate keys at every level before any observation.
	input, err := schemaregistry.ParseStrictJSON(data)
	return err == nil && reflect.DeepEqual(input, expected)
}

func completedObservation(id string, input, evidence map[string]any, observed time.Time) (adapter.InvokeResponse, error) {
	output := maps.Clone(input)
	maps.Copy(output, evidence)
	output["observed_at"] = observed
	encoded, err := json.Marshal(output)
	if err != nil {
		return adapter.InvokeResponse{}, errors.New("could not encode staging observer evidence")
	}
	return adapter.InvokeResponse{JSONRPC: "2.0", ID: id, Result: adapter.InvokeResult{
		Outcome: adapter.OutcomeCompleted, Output: encoded, ObservedAt: observed,
	}}, nil
}
