package controllerruntime

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestScriptedAdaptersRefuseOnlyTheOutageCapability(t *testing.T) {
	dir := t.TempDir()
	callLog := filepath.Join(dir, "game.jsonl")
	f := ManagementReferenceFixture{f: referenceFixture{fixture{dir: dir}}}
	p := &referenceProvider{directory: dir}
	if err := p.refuseCallIfRequested("game.restore", callLog); err != nil {
		t.Fatalf("call before the outage = %v, want accepted", err)
	}
	requireRefusals(t, f, "refusals before the outage", nil)
	f.RefuseCalls(t, "game.restore")
	if err := p.refuseCallIfRequested("hosting.instance.create", callLog); err != nil {
		t.Fatalf("another capability during the outage = %v, want accepted", err)
	}
	for _, capability := range []string{"game.install", "game.restore.inspect"} {
		if err := appendReferenceJSONLine(callLog, referenceCall{Capability: capability}); err != nil {
			t.Fatal(err)
		}
	}
	err := p.refuseCallIfRequested("game.restore", callLog)
	if !errors.Is(err, errReferenceOutage) || err.Error() != "the dependency is unavailable" {
		t.Fatalf("refused capability during the outage = %v, want %q", err, errReferenceOutage)
	}
	want := []ManagementReferenceRefusal{{Capability: "game.restore", CallsBefore: 2}}
	requireRefusals(t, f, "refusals during the outage", want)
	f.EndRefusals(t)
	if err := p.refuseCallIfRequested("game.restore", callLog); err != nil {
		t.Fatalf("call after the outage = %v, want accepted", err)
	}
	requireRefusals(t, f, "refusals after the outage", want)
}

func TestScriptedAdaptersReportAnUnreadableOutage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, referenceRefuseCalls), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := (&referenceProvider{directory: dir}).refuseCallIfRequested("game.restore", filepath.Join(dir, "game.jsonl"))
	if err == nil || err.Error() != "unexpected end of JSON input" {
		t.Fatalf("call with an unreadable outage = %v, want unexpected end of JSON input", err)
	}
	if _, err := os.Stat(filepath.Join(dir, referenceRefusedCalls)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an unreadable outage recorded a refusal: %v", err)
	}
}

// requireRefusals fails unless the fixture recorded exactly want.
func requireRefusals(t *testing.T, f ManagementReferenceFixture, what string, want []ManagementReferenceRefusal) {
	t.Helper()
	if got := f.Refusals(t); !slices.Equal(got, want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

// blockReferenceRecord puts a directory where the named record goes, so it
// can be neither appended to nor read, and returns the record's path.
func blockReferenceRecord(t *testing.T, dir, name string) string {
	t.Helper()
	record := filepath.Join(dir, name)
	if err := os.Mkdir(record, 0o700); err != nil {
		t.Fatal(err)
	}
	return record
}

// requirePathError fails unless err wraps the error op reported for path.
func requirePathError(t *testing.T, what string, err error, op, path string) {
	t.Helper()
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) || pathErr.Op != op || pathErr.Path != path {
		t.Fatalf("%s = %v, want the %s error for %s", what, err, op, path)
	}
}

func TestScriptedAdaptersStillRefuseWhenTheRefusalCannotBeRecorded(t *testing.T) {
	dir := t.TempDir()
	record := blockReferenceRecord(t, dir, referenceRefusedCalls)
	f := ManagementReferenceFixture{f: referenceFixture{fixture{dir: dir}}}
	f.RefuseCalls(t, "game.restore")
	err := (&referenceProvider{directory: dir}).refuseCallIfRequested("game.restore", filepath.Join(dir, "game.jsonl"))
	if !errors.Is(err, errReferenceOutage) || !strings.HasSuffix(err.Error(), "\nthe dependency is unavailable") {
		t.Fatalf("refused call with an unwritable record = %v, want it to end with %q", err, errReferenceOutage)
	}
	requirePathError(t, "refused call with an unwritable record", err, "open", record)
}

func TestScriptedAdaptersStillRefuseWhenTheirCallLogIsUnreadable(t *testing.T) {
	dir := t.TempDir()
	callLog := blockReferenceRecord(t, dir, "game.jsonl")
	f := ManagementReferenceFixture{f: referenceFixture{fixture{dir: dir}}}
	f.RefuseCalls(t, "game.restore")
	err := (&referenceProvider{directory: dir}).refuseCallIfRequested("game.restore", callLog)
	if !errors.Is(err, errReferenceOutage) {
		t.Fatalf("refused call with an unreadable call log = %v, want %q", err, errReferenceOutage)
	}
	requirePathError(t, "refused call with an unreadable call log", err, "read", callLog)
	requireRefusals(t, f, "refusals with an unreadable call log", []ManagementReferenceRefusal{{Capability: "game.restore", CallsBefore: 0}})
}

func TestScriptedAdaptersReportAnUnreadableRefusalRecord(t *testing.T) {
	dir := t.TempDir()
	record := blockReferenceRecord(t, dir, referenceRefusedCalls)
	refusals, err := readReferenceRefusals(dir)
	requirePathError(t, "refusals from an unreadable record", err, "read", record)
	if refusals != nil {
		t.Fatalf("refusals from an unreadable record = %v, want none", refusals)
	}
}

func TestScriptedAdaptersReportACorruptRefusalRecord(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, referenceRefusedCalls), []byte("{\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refusals, err := readReferenceRefusals(dir)
	if err == nil || err.Error() != "unexpected end of JSON input" || refusals != nil {
		t.Fatalf("refusals from a corrupt record = %v, %v, want unexpected end of JSON input", refusals, err)
	}
}

func TestReferenceJSONLinesOfAnEmptyRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), referenceRefusedCalls)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lines, err := referenceJSONLines(path)
	if err != nil || lines != nil {
		t.Fatalf("lines of an empty record = %q, %v, want none", lines, err)
	}
}
