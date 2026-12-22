package controllerruntime

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/velocityproxy"
)

// Read the guest identity from the separate simulated provider ledger.
func velocityInventory(dir string, resourceKey string) (velocityproxy.ResourceRef, error) {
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
	if key == "" || key != resourceKey || id != referenceReplacement {
		return empty, errors.New("replacement VM does not match the active wake")
	}
	return velocityproxy.ResourceRef{AdapterID: referenceHosting, EnvironmentID: referenceEnvironment, ResourceKind: "instance", ExternalID: id}, nil
}

func TestVelocityWakeInventory(t *testing.T) {
	dir := t.TempDir()
	const resourceKey = "synthetic-wake"
	if _, err := velocityInventory(dir, resourceKey); err == nil {
		t.Fatal("empty provider inventory accepted")
	}
	for file, value := range map[string]string{referenceVMLedger: resourceKey, referenceVMReplaced: referenceReplacement} {
		if err := referenceWriteJSON(filepath.Join(dir, file), value); err != nil {
			t.Fatal(err)
		}
	}
	got, err := velocityInventory(dir, resourceKey)
	if err != nil || got.ExternalID != referenceReplacement {
		t.Fatalf("missing replacement: %v", err)
	}
	const mismatch = "replacement VM does not match the active wake"
	if _, err := velocityInventory(dir, "unrelated"); err == nil || err.Error() != mismatch {
		t.Fatalf("wrong key: %v", err)
	}
	if err := referenceWriteJSON(filepath.Join(dir, referenceVMReplaced), referenceVM); err != nil {
		t.Fatal(err)
	}
	if _, err := velocityInventory(dir, resourceKey); err == nil || err.Error() != mismatch {
		t.Fatalf("old VM: %v", err)
	}
	if err := referenceWriteJSON(filepath.Join(dir, referenceVMReplaced), referenceReplacement); err != nil {
		t.Fatal(err)
	}
	if err := referenceWriteJSON(filepath.Join(dir, referenceVMDestroyed), referenceReplacement); err != nil {
		t.Fatal(err)
	}
	if _, err := velocityInventory(dir, resourceKey); err == nil || err.Error() != "provider reports a destroyed VM" {
		t.Fatalf("destroyed replacement: %v", err)
	}
}
