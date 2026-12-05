package idlescheduler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/config"
)

func TestIdleShutdownFromYAML(t *testing.T) {
	tests := []struct {
		name    string
		setting string
		delay   time.Duration
		reason  string
	}{
		{"example default", "      idle_shutdown: 15m\n", 15 * time.Minute, ReasonShutdownDue},
		{"omitted uses default", "", 15 * time.Minute, ReasonShutdownDue},
		{"null uses default", "      idle_shutdown: null\n", 15 * time.Minute, ReasonShutdownDue},
		{"explicit opt-out", "      idle_shutdown: disabled\n", 0, ReasonIdleShutdownDisabled},
		{"custom duration", "      idle_shutdown: 30m\n", 30 * time.Minute, ReasonShutdownDue},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			profile, err := loadIdleProfile(t, tc.setting)
			if err != nil {
				t.Fatal(err)
			}
			server := idleServer()
			server.ID = profile.ID
			if err := server.ConfigureLifecycle(profile.Lifecycle); err != nil {
				t.Fatal(err)
			}
			if server.IdleShutdown != tc.delay {
				t.Fatalf("idle shutdown delay = %v, want %v", server.IdleShutdown, tc.delay)
			}
			h := newHarness(t, at(53), server)
			wantRequest := tc.delay > 0
			if wantRequest {
				assertPlan(t, h, 55)
				h.clock.set(at(55))
			}
			got := h.tickOne(t)
			if got.Err != nil || got.Reason != tc.reason || got.ShutdownRequested != wantRequest {
				t.Fatalf("outcome = %+v, want reason %q and requested %v", got, tc.reason, wantRequest)
			}
			wantCount := 0
			if wantRequest {
				wantCount = 1
			}
			if h.requester.count() != wantCount || h.scheduler.InFlight(server.ID) != wantRequest {
				t.Fatalf("requests = %d, in flight = %v; want %d and %v", h.requester.count(), h.scheduler.InFlight(server.ID), wantCount, wantRequest)
			}
		})
	}
}

func TestInvalidIdleShutdownDurationsFromYAML(t *testing.T) {
	const want = "servers[0].lifecycle.idle_shutdown must be greater than zero and no more than 168h"
	for _, value := range []string{"0s", "-1m", "169h", "disable", "false"} {
		t.Run(value, func(t *testing.T) {
			_, err := loadIdleProfile(t, "      idle_shutdown: "+value+"\n")
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("error = %v, want %q", err, want)
			}
		})
	}
}

func TestConfigureLifecycleRejectsInvalidDelayWithoutChangingPolicy(t *testing.T) {
	server := idleServer()
	policy := config.ServerLifecycle{IdleShutdown: "0s"}
	err := server.ConfigureLifecycle(policy)
	const want = "idle scheduler: idle_shutdown must be greater than zero and no more than 168h"
	if errText(err) != want || server.IdleShutdown != 30*time.Minute {
		t.Fatalf("error = %v, idle delay = %v, want %q and unchanged delay", err, server.IdleShutdown, want)
	}
}

func loadIdleProfile(t *testing.T, setting string) (config.ServerProfile, error) {
	t.Helper()
	data, err := os.ReadFile("../../configs/controller.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const line = "      idle_shutdown: 15m\n"
	if !strings.Contains(string(data), line) {
		t.Fatal("example config is missing the test's idle shutdown setting")
	}
	path := filepath.Join(t.TempDir(), "controller.yaml")
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), line, setting, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		return config.ServerProfile{}, err
	}
	return cfg.Servers[0], nil
}
