package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const referenceRecoverYAML = `        recover:
          health_check_ids: [paper.tick-health, paper.log-health]
          grace_period_seconds: 120
          max_attempts: 2
          window: 6h
          cooldown: 30m
`

func TestParseReferenceRecover(t *testing.T) {
	base := validConfig + referenceLifecycleYAML
	parsed, err := Parse(strings.NewReader(base))
	if err != nil {
		t.Fatal(err)
	}
	if got := parsed.Servers[1].Lifecycle.Reference.Recover; got != nil {
		t.Fatalf("recover without a block = %+v, want nil", got)
	}
	parsed, err = Parse(strings.NewReader(base + referenceRecoverYAML))
	if err != nil {
		t.Fatal(err)
	}
	want := &ReferenceRecover{HealthCheckIDs: []string{"paper.tick-health", "paper.log-health"},
		GracePeriodSeconds: 120, MaxAttempts: 2, Window: "6h", Cooldown: "30m"}
	got := parsed.Servers[1].Lifecycle.Reference.Recover
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("recover = %+v, want %+v", got, want)
	}
	window, cooldown, err := got.Durations()
	if err != nil || window != 6*time.Hour || cooldown != 30*time.Minute {
		t.Fatalf("durations = %v, %v, %v", window, cooldown, err)
	}
}

func TestReferenceRecoverLimits(t *testing.T) {
	valid := func() ReferenceRecover {
		return ReferenceRecover{HealthCheckIDs: []string{"tick"}, GracePeriodSeconds: 1, MaxAttempts: 1, Window: "1h", Cooldown: "0s"}
	}
	manyIDs := make([]string, 65)
	for i := range manyIDs {
		manyIDs[i] = "check" + strings.Repeat("a", i)
	}
	const (
		idCount  = "recover.health_check_ids must list 1-64 check IDs"
		idFormat = "recover.health_check_ids entries must be 1-160 lower-case letters, digits, dots, underscores or hyphens, starting with a letter"
		grace    = "recover.grace_period_seconds must be 1-600"
		attempts = "recover.max_attempts must be 1-10"
		duration = "recover.window and .cooldown must be durations such as 6h or 30m"
		window   = "recover.window must be greater than zero and at most 168h"
		cooldown = "recover.cooldown must not be negative or longer than window"
	)
	for _, tc := range []struct {
		name   string
		change func(*ReferenceRecover)
		want   []string
	}{
		{"smallest", func(*ReferenceRecover) {}, nil},
		{"largest", func(r *ReferenceRecover) {
			r.HealthCheckIDs, r.GracePeriodSeconds, r.MaxAttempts, r.Window, r.Cooldown = manyIDs[:64], 600, 10, "168h", "168h"
		}, nil},
		{"no checks", func(r *ReferenceRecover) { r.HealthCheckIDs = nil }, []string{idCount}},
		{"too many checks", func(r *ReferenceRecover) { r.HealthCheckIDs = manyIDs }, []string{idCount}},
		{"upper-case check", func(r *ReferenceRecover) { r.HealthCheckIDs = []string{"Tick"} }, []string{idFormat}},
		{"long check", func(r *ReferenceRecover) { r.HealthCheckIDs = []string{"a" + strings.Repeat("b", 160)} }, []string{idFormat}},
		{"repeated check", func(r *ReferenceRecover) { r.HealthCheckIDs = []string{"tick", "tick"} }, []string{"recover.health_check_ids must not repeat a check ID"}},
		{"no grace", func(r *ReferenceRecover) { r.GracePeriodSeconds = 0 }, []string{grace}},
		{"long grace", func(r *ReferenceRecover) { r.GracePeriodSeconds = 601 }, []string{grace}},
		{"no attempts", func(r *ReferenceRecover) { r.MaxAttempts = 0 }, []string{attempts}},
		{"many attempts", func(r *ReferenceRecover) { r.MaxAttempts = 11 }, []string{attempts}},
		{"no window", func(r *ReferenceRecover) { r.Window = "" }, []string{duration}},
		{"no cooldown", func(r *ReferenceRecover) { r.Cooldown = "" }, []string{duration}},
		{"zero window", func(r *ReferenceRecover) { r.Window = "0s" }, []string{window}},
		{"long window", func(r *ReferenceRecover) { r.Window = "168h1s" }, []string{window}},
		{"negative cooldown", func(r *ReferenceRecover) { r.Cooldown = "-1s" }, []string{cooldown}},
		{"cooldown over window", func(r *ReferenceRecover) { r.Cooldown = "61m" }, []string{cooldown}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recovery := valid()
			tc.change(&recovery)
			var problems []string
			validateReferenceRecover(&problems, "recover", &recovery)
			if !reflect.DeepEqual(problems, tc.want) {
				t.Fatalf("problems = %q, want %q", problems, tc.want)
			}
		})
	}
}

// TestParseRefusesAnUnusableReferenceRecover parses whole files, so a check
// that is not wired into the lifecycle validation is noticed.
func TestParseRefusesAnUnusableReferenceRecover(t *testing.T) {
	const label = "servers[1].lifecycle.reference."
	for name, tc := range map[string]struct{ text, want string }{
		"invalid limit": {validConfig + referenceLifecycleYAML + strings.Replace(referenceRecoverYAML, "max_attempts: 2", "max_attempts: 0", 1),
			label + "recover.max_attempts must be 1-10"},
		"with backup": {referenceBackupConfig(backupStagingYAML) + referenceRecoverYAML,
			label + "recover cannot be combined with backup until proxy drain is integrated"},
	} {
		if _, err := Parse(strings.NewReader(tc.text)); err == nil || err.Error() != "configuration is invalid:\n - "+tc.want {
			t.Errorf("%s: parse = %v, want only %q", name, err, tc.want)
		}
	}
	var problems []string
	validateReferenceLifecycle(&problems, "reference", &ReferenceLifecycle{Recover: &ReferenceRecover{}, Restore: &ReferenceRestore{}})
	if want := "reference.recover cannot be combined with restore until proxy drain is integrated"; !slices.Contains(problems, want) {
		t.Errorf("problems with restore = %q, want %q among them", problems, want)
	}
}
