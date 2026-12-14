//go:build !linux

package controllersetup

import (
	"context"
	"os"
	"testing"
)

func TestNonLinuxRefusesDebianInstallBeforeHostMutation(t *testing.T) {
	value := loadExampleConfig(t)
	layout := buildTestPlan(t, value).Layout
	bundle, err := BuildInstallBundle(value, layout, []byte("synthetic controller"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	operations := &fakeInstallerHost{}
	fakeDebian := Host{OSReleaseID: "debian", Systemd: true}
	err = ApplyInstallBundle(context.Background(), root, fakeDebian, bundle, operations)
	if err == nil || err.Error() != "installation requires a supported Debian/systemd host" {
		t.Fatalf("apply off Linux = %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("unsupported install touched the filesystem: entries=%v err=%v", entries, err)
	}
	if operations.ensureCalls != 0 || operations.chownCalls != 0 || operations.reloadCalls != 0 {
		t.Fatalf("unsupported install touched the filesystem or host: entries=%v operations=%+v err=%v", entries, operations, err)
	}
}

func TestNonLinuxRefusesDebianCredentialStoreInspection(t *testing.T) {
	err := VerifyStoredCredentials(preflightConfig("example"), t.TempDir(), "/etc/credstore.encrypted")
	if err == nil || err.Error() != "stored systemd credential verification requires Linux permissions" {
		t.Fatalf("credential preflight off Linux = %v", err)
	}
}
