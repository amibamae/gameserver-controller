package controllerruntime

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestScriptedAdaptersRefuseOnlyTheOutageCapability(t *testing.T) {
	dir := t.TempDir()
	f := ManagementReferenceFixture{f: referenceFixture{fixture{dir: dir}}}
	p := &referenceProvider{directory: dir}
	if err := p.refuseCallIfRequested("game.restore"); err != nil {
		t.Fatalf("call before the outage = %v, want accepted", err)
	}
	if got := f.RefusedCalls(t); got != 0 {
		t.Fatalf("refused calls before the outage = %d, want 0", got)
	}
	f.RefuseCalls(t, "game.restore")
	if err := p.refuseCallIfRequested("hosting.instance.create"); err != nil {
		t.Fatalf("another capability during the outage = %v, want accepted", err)
	}
	err := p.refuseCallIfRequested("game.restore")
	if !errors.Is(err, errReferenceOutage) || err.Error() != "the dependency is unavailable" {
		t.Fatalf("refused capability during the outage = %v, want %q", err, errReferenceOutage)
	}
	if got := f.RefusedCalls(t); got != 1 {
		t.Fatalf("refused calls during the outage = %d, want 1", got)
	}
	f.EndRefusals(t)
	if err := p.refuseCallIfRequested("game.restore"); err != nil {
		t.Fatalf("call after the outage = %v, want accepted", err)
	}
	if got := f.RefusedCalls(t); got != 1 {
		t.Fatalf("refused calls after the outage = %d, want 1", got)
	}
}

func TestScriptedAdaptersReportAnUnreadableOutage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, referenceRefuseCalls), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := (&referenceProvider{directory: dir}).refuseCallIfRequested("game.restore")
	if err == nil || err.Error() != "unexpected end of JSON input" {
		t.Fatalf("call with an unreadable outage = %v, want unexpected end of JSON input", err)
	}
	if _, err := os.Stat(filepath.Join(dir, referenceRefusedCalls)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an unreadable outage recorded a refusal: %v", err)
	}
}
