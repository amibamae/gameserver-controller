package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/amibamae/gameserver-controller/internal/acceptance"
	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/credential"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Errors the management API maps to protocol problems.
var (
	// ErrUnsupportedOperation: no runnable workflow for the operation type
	// (core.operation.unsupported_type).
	ErrUnsupportedOperation = errors.New("the controller has no runnable workflow for this operation type")
	// ErrNotAuthorized: the actor lacks the exact scope (core.authorization.denied).
	ErrNotAuthorized = errors.New("the actor is not authorized for this operation")
	// ErrNoIdempotencyKeys: the controller was built without idempotency keys.
	ErrNoIdempotencyKeys = errors.New("controller.idempotency_keys are not configured")
)

// PermissionFor is the scope permission an operation type needs. Every
// server operation type uses its own name, for example server.start.
func PermissionFor(operationType string) string { return operationType }

// SupportsOperation reports whether this runtime can run operations of the
// given type to completion.
func (r *Runtime) SupportsOperation(operationType string) bool {
	definition, ok := r.definitions.Lookup(operationType)
	if operationType == "server.define" {
		return ok
	}
	_, supported := definition.(acceptance.OperationPlanner)
	return supported && r.referenceProfiles != nil && r.referenceProfiles.anySupports(operationType)
}

// SupportsServerOperation checks support for a particular server, including
// whether its validated deployment profile opts into reference operations.
func (r *Runtime) SupportsServerOperation(operationType, serverID, environmentID string) bool {
	if !r.SupportsOperation(operationType) {
		return false
	}
	if operationType == "server.define" {
		return true
	}
	profile, configured := r.referenceProfiles.servers[serverID]
	return configured && profile.server.EnvironmentID == environmentID && profile.supportsOperation(operationType)
}

// Descriptors returns the registered adapter descriptors, sorted by ID.
func (r *Runtime) Descriptors() []adapter.Descriptor {
	descriptors := make([]adapter.Descriptor, 0, len(r.adapters))
	for _, id := range r.AdapterIDs() {
		if descriptor, err := r.Registry.Descriptor(id); err == nil {
			descriptors = append(descriptors, descriptor)
		}
	}
	slices.SortFunc(descriptors, func(a, b adapter.Descriptor) int {
		switch {
		case a.AdapterID < b.AdapterID:
			return -1
		case a.AdapterID > b.AdapterID:
			return 1
		}
		return 0
	})
	return descriptors
}

// Accept validates, authorizes, plans, and durably records one operation for
// an authenticated principal, then queues it for the runner. replayed is
// true when the idempotency key matched an earlier identical request.
func (r *Runtime) Accept(ctx context.Context, principal authkey.Principal, idempotencyKey string, record store.OperationRecord) (store.StoredOperation, bool, error) {
	if r.keyring == nil {
		return store.StoredOperation{}, false, ErrNoIdempotencyKeys
	}
	validator, err := acceptance.NewSchemaRequestValidator(r.Schemas)
	if err != nil {
		return store.StoredOperation{}, false, err
	}
	service, err := acceptance.NewService(r.Store, validator, scopeAuthorizer{principal: principal, runtime: r},
		acceptance.LogicalServerLockPolicy{}, acceptance.OperationPlanFunc(r.plan), r.keyring)
	if err != nil {
		return store.StoredOperation{}, false, err
	}
	record.ProtocolVersion = r.Schemas.ProtocolVersion()
	record = bindDestroyTarget(record)
	accepted, replayed, err := service.Accept(ctx, principal.ActorID, idempotencyKey, record)
	if err != nil {
		return accepted, replayed, err
	}
	if r.runner != nil && !protocolstate.IsTerminalOperation(accepted.Record.Status) {
		r.runner.submit(accepted.Record.OperationID)
	}
	return accepted, replayed, nil
}

// bindDestroyTarget sets a server.destroy target to the instance the request
// names in its required expected_instance_ref. The destroy workflow refuses
// the plan unless both name the server's current instance, and the capacity
// release records that instance from the target.
func bindDestroyTarget(record store.OperationRecord) store.OperationRecord {
	if record.OperationType != "server.destroy" || len(record.Target.InstanceRef) != 0 {
		return record
	}
	var parameters struct {
		ExpectedInstanceRef json.RawMessage `json:"expected_instance_ref"`
	}
	// Malformed parameters leave the target unset. Request validation refuses
	// them, and the plan refuses a destroy without a target instance.
	if json.Unmarshal(record.RequestSnapshot.Parameters, &parameters) == nil {
		record.Target.InstanceRef = parameters.ExpectedInstanceRef
	}
	return record
}

// plan builds the trusted step plan. server.define has no adapter steps.
func (r *Runtime) plan(ctx context.Context, record store.OperationRecord) ([]store.OperationStep, error) {
	if err := r.checkPlanAvailability(record.OperationType, record.Target); err != nil {
		return nil, err
	}
	if record.OperationType == "server.define" {
		return nil, nil
	}
	definition, _ := r.definitions.Lookup(record.OperationType)
	planner, ok := definition.(acceptance.OperationPlanner)
	if !ok {
		return nil, ErrUnsupportedOperation
	}
	return planner.BuildPlan(ctx, record)
}

func (r *Runtime) checkPlanAvailability(operationType string, target store.OperationTarget) error {
	if operationType == "server.define" {
		if !r.SupportsOperation(operationType) {
			return ErrUnsupportedOperation
		}
		return nil
	}
	if _, configured := r.servers[target.ServerID]; !configured {
		return r.CheckNetwork(target.ServerID)
	}
	if !r.SupportsServerOperation(operationType, target.ServerID, target.EnvironmentID) {
		return ErrUnsupportedOperation
	}
	return r.CheckNetwork(target.ServerID)
}

// scopeAuthorizer checks the principal's exact scopes, as in
// protocol/management-api/authorization.md.
type scopeAuthorizer struct {
	principal authkey.Principal
	runtime   *Runtime
}

func (a scopeAuthorizer) AuthorizeTarget(_ context.Context, actorID string, record store.OperationRecord) error {
	target := record.Target
	if actorID != a.principal.ActorID || !HasScope(a.principal, PermissionFor(record.OperationType), target.EnvironmentID, target.ServerID) {
		return ErrNotAuthorized
	}
	if record.OperationType == "server.backup" && !HasScope(a.principal, "storage.backup.write", target.EnvironmentID, target.ServerID) {
		return ErrNotAuthorized
	}
	return nil
}

func (a scopeAuthorizer) AuthorizeOperation(ctx context.Context, actorID string, record store.OperationRecord) error {
	if err := a.AuthorizeTarget(ctx, actorID, record); err != nil {
		return err
	}
	if !a.runtime.SupportsServerOperation(record.OperationType, record.Target.ServerID, record.Target.EnvironmentID) {
		return ErrUnsupportedOperation
	}
	return nil
}

// HasScope reports whether the principal holds exactly this scope. Scopes
// never match by prefix or wildcard.
func HasScope(principal authkey.Principal, permission, environmentID, resourceID string) bool {
	return slices.Contains(principal.Scopes, authkey.Scope{Permission: permission, Environment: environmentID, Resource: resourceID})
}

// buildKeyring reads the configured idempotency keys from systemd
// credentials. Without configured keys it returns nil and the management API
// cannot accept operations.
func buildKeyring(keys config.IdempotencyKeys, credentialDirectory string) (*acceptance.Keyring, error) {
	if len(keys.Versions) == 0 {
		return nil, nil
	}
	resolver, err := credential.NewResolver(credentialDirectory)
	if err != nil {
		return nil, fmt.Errorf("controller.idempotency_keys need systemd credentials: %w", err)
	}
	material := map[string][]byte{}
	defer func() {
		for _, key := range material {
			clear(key)
		}
	}()
	for version, reference := range keys.Versions {
		if err := resolver.WithCredential(reference, func(secret []byte) error {
			material[version] = append([]byte(nil), secret...)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("idempotency key %s is unavailable", version)
		}
	}
	keyring, err := acceptance.NewKeyring(keys.Active, material)
	if err != nil {
		return nil, fmt.Errorf("controller.idempotency_keys: %w", err)
	}
	return keyring, nil
}

func (a scopeAuthorizer) AuthorizeReplay(ctx context.Context, actorID string, record store.OperationRecord) error {
	if err := a.AuthorizeTarget(ctx, actorID, record); err != nil {
		return err
	}
	return a.runtime.checkPlanAvailability(record.OperationType, record.Target)
}
