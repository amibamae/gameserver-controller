package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/adapterprocess"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/stagingattach"
	"github.com/amibamae/gameserver-controller/internal/stagingobserver"
)

const (
	paperFixtureProfileEnv = "GSC_STAGING_PAPER_FIXTURE_PROFILE"
	paperFixtureMachineEnv = "GSC_STAGING_PAPER_FIXTURE_MACHINE_ID_FILE"
)

func TestPaperObserverProcessRefusesChangedArtifact(t *testing.T) {
	profile, profilePath, machinePath := paperFixture(t)
	registry := paperProcessRegistry(t, profile.Target, profilePath, machinePath)
	pins := paperProcessPins(profile.Target)
	if err := stagingattach.VerifyGuest(t.Context(), registry, pins); err != nil {
		t.Fatalf("verify original artifact: %v", err)
	}

	// Replace the contents with an equal-length fixture. The same observer
	// process must read the file again and refuse the changed digest.
	artifactPath := filepath.Join(profile.Paper.Root, "paper.jar")
	writeObserverFixture(t, artifactPath, "abd")
	err := stagingattach.VerifyGuest(t.Context(), registry, pins)
	const refusal = "game.validate_installation did not return a valid completed observation"
	if err == nil || err.Error() != refusal {
		t.Fatalf("verify changed artifact = %v, want %q", err, refusal)
	}

	writeObserverFixture(t, artifactPath, "abc")
	if err := stagingattach.VerifyGuest(t.Context(), registry, pins); err != nil {
		t.Fatalf("verify restored fixture through the same process: %v", err)
	}
}

func paperProcessPins(pins stagingobserver.Pins) stagingattach.GuestPins {
	return stagingattach.GuestPins{
		ServerID: pins.ServerID, EnvironmentID: pins.EnvironmentID, HostingAdapterID: pins.HostingAdapterID,
		InstanceID: pins.InstanceID, UnitID: pins.UnitID, ReleaseID: pins.ReleaseID,
		ExecutionAdapterID: pins.ExecutionAdapterID, GameAdapterID: pins.GameAdapterID,
		Artifacts: map[string]string{"server-jar": testArtifactSHA256},
	}
}

func paperProcessRegistry(t *testing.T, pins stagingobserver.Pins, profilePath, machinePath string) *adapter.Registry {
	t.Helper()
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := adapter.NewRegistry(schemas)
	if err != nil {
		t.Fatal(err)
	}
	// The real Paper process is the subject of this regression. Supply a
	// synthetic stopped-unit observation on the execution side.
	unit, err := stagingobserver.NewSystemd(registry.ProtocolVersion(), pins, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, observer := range []adapter.Implementation{unit, startPaperFixtureProcess(t, schemas, profilePath, machinePath)} {
		if err := registry.Register(observer); err != nil {
			t.Fatal(err)
		}
	}
	return registry
}

func startPaperFixtureProcess(t *testing.T, schemas *schemaregistry.Registry, profilePath, machinePath string) *adapterprocess.Process {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	process, err := adapterprocess.Start(t.Context(), schemas, adapterprocess.Config{
		Path:              executable,
		Args:              []string{"-test.run=^TestHelperPaperObserverProcess$"},
		Env:               []string{paperFixtureProfileEnv + "=" + profilePath, paperFixtureMachineEnv + "=" + machinePath},
		ControllerID:      "staging-observer-fixture",
		ControllerVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := process.Close(); err != nil {
			t.Errorf("close Paper fixture observer: %v", err)
		}
	})
	return process
}

// TestHelperPaperObserverProcess runs the same command path with a synthetic
// profile and guest identity supplied by the parent test.
func TestHelperPaperObserverProcess(t *testing.T) {
	profilePath := os.Getenv(paperFixtureProfileEnv)
	if profilePath == "" {
		return
	}
	streams := commandIO{input: os.Stdin, output: os.Stdout, diagnostics: os.Stderr}
	if err := run(t.Context(), []string{"--component", "paper", "--profile", profilePath},
		streams, os.Getenv(paperFixtureMachineEnv)); err != nil {
		t.Fatal(err)
	}
	// The test runner's PASS footer would be outside the JSON-RPC protocol.
	os.Exit(0)
}
