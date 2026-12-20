package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/velocityproxy"
)

// VelocityGuest comes from trusted provisioning inventory keyed by the durable
// resource key. None of these fields may come from the proxy or guest.
type VelocityGuest struct {
	ResourceKey string
	Instance    velocityproxy.ResourceRef
	Peer        velocityproxy.PrivatePeer
}

type wakeStore interface {
	GetOperation(string) (store.StoredOperation, error)
	GetCapacityReservation(string) (store.CapacityReservation, error)
	GetLogicalServer(string, string) (store.StoredLogicalServer, error)
}

type wakeProof struct {
	operation, generation string
	guest                 VelocityGuest
}

type restoredWorld struct {
	Server      string                           `json:"server_id"`
	Environment string                           `json:"environment_id"`
	Backup      string                           `json:"restored_backup_id"`
	Generation  string                           `json:"data_generation_id"`
	State       string                           `json:"lifecycle_state"`
	Instance    velocityproxy.ResourceRef        `json:"instance_ref"`
	Ready       velocityproxy.ReadinessAssertion `json:"readiness_assertion"`
}

func (w *wakePublisher) result(id string) (restoredWorld, error) {
	var result struct {
		Type string        `json:"operation_type"`
		Data restoredWorld `json:"operation_data"`
	}
	op, err := w.store.GetOperation(id)
	if err != nil {
		return restoredWorld{}, err
	}
	r := op.Record
	provisioned := id != "" && r.OperationID == id && r.OperationType == "server.provision" && r.Status == protocolstate.OperationSucceeded
	if !provisioned || r.Target.EnvironmentID != "staging" || r.Target.ServerID != w.ServerID {
		return restoredWorld{}, errors.New("wake requires a successful staging provision")
	}
	var request referenceProvisionSelection
	if json.Unmarshal(r.RequestSnapshot.Parameters, &request) != nil || request.RestoreBackupID != w.BackupID || request.HostingAdapterID != w.HostingAdapterID {
		return restoredWorld{}, errors.New("wake provision does not match the pinned request")
	}
	if json.Unmarshal(r.Result, &result) != nil || result.Type != r.OperationType || !w.matches(result.Data) {
		return restoredWorld{}, errors.New("wake result does not identify the restored staging world")
	}
	return result.Data, nil
}

func (w *wakePublisher) matches(d restoredWorld) bool {
	ref := d.Instance
	restored := d.Server == w.ServerID && d.Environment == "staging" && d.Backup == w.BackupID && d.Generation != ""
	instance := ref.EnvironmentID == "staging" && ref.AdapterID == w.HostingAdapterID && ref.ResourceKind == "instance" && ref.ExternalID != ""
	return restored && instance && d.State == "ready"
}

func (w *wakePublisher) target(ref velocityproxy.ResourceRef) velocityproxy.BackendTarget {
	return velocityproxy.BackendTarget{ServerID: w.ServerID, EnvironmentID: "staging", BackendID: w.BackendID, InstanceRef: ref}
}

func (w *wakePublisher) inventory(ctx context.Context, id string, ref velocityproxy.ResourceRef) (VelocityGuest, error) {
	r, err := w.store.GetCapacityReservation(id)
	if err != nil {
		return VelocityGuest{}, err
	}
	active := r.State == store.CapacityActive && r.OperationID == id && r.ServerID == w.ServerID && r.EnvironmentID == "staging"
	if !active || r.ProviderAdapterID != ref.AdapterID || r.ProviderInstanceID != ref.ExternalID || r.ResourceKey == "" {
		return VelocityGuest{}, errors.New("wake has no matching active reservation")
	}
	guest, err := w.Lookup(ctx, r.ResourceKey)
	if err != nil {
		return VelocityGuest{}, err
	}
	if guest.ResourceKey != r.ResourceKey || guest.Instance != ref {
		return VelocityGuest{}, errors.New("private guest does not match the wake reservation")
	}
	return guest, nil
}

func (w *wakePublisher) prove(ctx context.Context, id string) (wakeProof, error) {
	world, err := w.result(id)
	if err != nil {
		return wakeProof{}, err
	}
	guest, err := w.inventory(ctx, id, world.Instance)
	if err != nil {
		return wakeProof{}, err
	}
	current, err := w.store.GetLogicalServer("staging", w.ServerID)
	if err != nil {
		return wakeProof{}, err
	}
	if !world.current(current.Record, id) || !world.Ready.CurrentFor(w.target(world.Instance), time.Now()) {
		return wakeProof{}, errors.New("wake readiness is no longer current")
	}
	return wakeProof{id, world.Generation, guest}, nil
}

func (d restoredWorld) current(server store.LogicalServer, id string) bool {
	var ref velocityproxy.ResourceRef
	owner := server.ServerID == d.Server && server.EnvironmentID == d.Environment && server.LastOperationID == id
	ready := server.LifecycleState == protocolstate.ServerReady && server.DataGenerationStatus == "known" && server.DataGenerationID == d.Generation
	return owner && ready && json.Unmarshal(server.InstanceRef, &ref) == nil && ref == d.Instance
}
