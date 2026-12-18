package controllerruntime

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/velocityproxy"
)

// VelocityReplacement checks the independent provider ledger against the
// durable reservation. Never use a management response as the inventory.
func (f ManagementReferenceFixture) VelocityReplacement(controller *Runtime, operationID string) (velocityproxy.ResourceRef, error) {
	var empty velocityproxy.ResourceRef
	reservation, err := controller.Store.GetCapacityReservation(operationID)
	if err != nil {
		return empty, err
	}
	if reservation.State != store.CapacityActive || reservation.OperationID != operationID {
		return empty, errors.New("no active reservation for wake")
	}
	if reservation.ProviderAdapterID != referenceHosting || reservation.EnvironmentID != referenceEnvironment || reservation.ServerID != referenceServer {
		return empty, errors.New("reservation does not match the staging target")
	}
	return velocityInventory(f.f.dir, reservation)
}

func velocityInventory(dir string, reservation store.CapacityReservation) (velocityproxy.ResourceRef, error) {
	var key, id string
	var empty velocityproxy.ResourceRef
	if err := referenceReadJSON(filepath.Join(dir, referenceVMLedger), &key); err != nil {
		return empty, err
	}
	if err := referenceReadJSON(filepath.Join(dir, referenceVMReplaced), &id); err != nil {
		return empty, err
	}
	if referenceFileExists(dir, referenceVMDestroyed) {
		return empty, errors.New("provider reports a destroyed VM")
	}
	if key == "" || key != reservation.ResourceKey || id != referenceReplacement || id != reservation.ProviderInstanceID {
		return empty, errors.New("replacement VM does not match the active wake")
	}
	return velocityproxy.ResourceRef{AdapterID: reservation.ProviderAdapterID, EnvironmentID: reservation.EnvironmentID, ResourceKind: "instance", ExternalID: id}, nil
}

func TestVelocityWakeInventory(t *testing.T) {
	dir := t.TempDir()
	reservation := store.CapacityReservation{ProviderAdapterID: referenceHosting, EnvironmentID: referenceEnvironment,
		ResourceKey: "synthetic-wake", ProviderInstanceID: referenceReplacement}
	if _, err := velocityInventory(dir, reservation); err == nil {
		t.Fatal("empty provider inventory accepted")
	}
	for file, value := range map[string]string{referenceVMLedger: reservation.ResourceKey, referenceVMReplaced: referenceReplacement} {
		if err := referenceWriteJSON(filepath.Join(dir, file), value); err != nil {
			t.Fatal(err)
		}
	}
	got, err := velocityInventory(dir, reservation)
	if err != nil || got.ExternalID != referenceReplacement {
		t.Fatalf("missing replacement: %v", err)
	}
	old := reservation
	old.ProviderInstanceID = referenceVM
	other := reservation
	other.ResourceKey = "unrelated"
	for _, bad := range []store.CapacityReservation{old, other} {
		if _, err := velocityInventory(dir, bad); err == nil || err.Error() != "replacement VM does not match the active wake" {
			t.Fatalf("wrong reservation: %v", err)
		}
	}
	if err := referenceWriteJSON(filepath.Join(dir, referenceVMDestroyed), referenceReplacement); err != nil {
		t.Fatal(err)
	}
	if _, err := velocityInventory(dir, reservation); err == nil || err.Error() != "provider reports a destroyed VM" {
		t.Fatalf("destroyed replacement: %v", err)
	}
}
