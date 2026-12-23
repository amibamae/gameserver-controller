package controllerruntime

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

var errReferenceStoreOutage = errors.New("the operation store cannot write")

// ManagementReferenceStoreOutage is the controller's own bbolt store, except
// that during an outage it refuses the engine's UpdateOperation and
// UpdateOperationAndLogicalServer writes. Reads and every other write still
// work. It stands for a full or failing disk; the refusal itself is scripted.
type ManagementReferenceStoreOutage struct {
	*store.BoltStore
	mu       sync.Mutex
	after    string
	refusing bool
	refused  int
}

// OpenWakeableWithStoreOutage is OpenWakeable with an engine that writes
// through the returned outage, which refuses nothing until StartAfter.
func (f ManagementReferenceFixture) OpenWakeableWithStoreOutage(t *testing.T) (*Runtime, *ManagementReferenceStoreOutage) {
	t.Helper()
	controller, text := f.OpenWakeable(t)
	defaults := f.f.load(t, text).Controller.Defaults
	timeout, err := time.ParseDuration(defaults.OperationTimeout)
	if err != nil {
		t.Fatal(err)
	}
	outage := &ManagementReferenceStoreOutage{BoltStore: controller.Store}
	controller.Engine, err = workflow.NewEngine(outage, controller.Registry, controller.Schemas, controller.definitions,
		denyResume{}, timeout, operationAttempts(defaults))
	if err != nil {
		t.Fatal(err)
	}
	return controller, outage
}

// StartAfter starts the outage at the write that would record capability's
// step as succeeded, so the call took effect and its result is lost.
func (o *ManagementReferenceStoreOutage) StartAfter(capability string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.after = capability
}

// End lets the store write again.
func (o *ManagementReferenceStoreOutage) End() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.after, o.refusing = "", false
}

// WaitRefused waits until the store has refused count writes.
func (o *ManagementReferenceStoreOutage) WaitRefused(t *testing.T, ctx context.Context, count int) {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for o.refusals() < count {
		select {
		case <-ctx.Done():
			t.Fatalf("the store refused %d writes, want %d", o.refusals(), count)
		case <-ticker.C:
		}
	}
}

func (o *ManagementReferenceStoreOutage) refusals() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.refused
}

func (o *ManagementReferenceStoreOutage) refuse(next store.OperationRecord) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.refusing {
		o.refusing = o.after != "" && slices.ContainsFunc(next.Steps, func(step store.OperationStep) bool {
			return step.CapabilityName == o.after && step.Status == protocolstate.StepSucceeded
		})
	}
	if !o.refusing {
		return nil
	}
	o.refused++
	return errReferenceStoreOutage
}

func (o *ManagementReferenceStoreOutage) UpdateOperation(expectedRevision uint64, next store.OperationRecord) (store.StoredOperation, error) {
	if err := o.refuse(next); err != nil {
		return store.StoredOperation{}, err
	}
	return o.BoltStore.UpdateOperation(expectedRevision, next)
}

func (o *ManagementReferenceStoreOutage) UpdateOperationAndLogicalServer(expectedRevision uint64, next store.OperationRecord, serverRevision uint64, server store.LogicalServer) (store.StoredOperation, store.StoredLogicalServer, error) {
	if err := o.refuse(next); err != nil {
		return store.StoredOperation{}, store.StoredLogicalServer{}, err
	}
	return o.BoltStore.UpdateOperationAndLogicalServer(expectedRevision, next, serverRevision, server)
}
