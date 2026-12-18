package controllerruntime_test

import (
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/amibamae/gameserver-controller/internal/simulation"
)

// Environment variables that configure TestLifecycleReliability. With none
// set it runs the CI smoke suite: one trial of every scenario.
const (
	reliabilityTrialsEnv   = "GSC_RELIABILITY_TRIALS"
	reliabilitySeedEnv     = "GSC_RELIABILITY_SEED"
	reliabilityFirstEnv    = "GSC_RELIABILITY_FIRST"
	reliabilityParallelEnv = "GSC_RELIABILITY_PARALLEL"
	reliabilityDurationEnv = "GSC_RELIABILITY_MAX_DURATION"
	reliabilityScenarioEnv = "GSC_RELIABILITY_SCENARIO"
	reliabilityReportEnv   = "GSC_RELIABILITY_REPORT"
	reliabilityRevisionEnv = "GSC_RELIABILITY_REVISION"
)

// Bounds keep a run's processes, temporary directories and duration
// limited. Each running trial owns one controller, four adapter processes
// and one temporary directory, removed when the trial ends.
const (
	reliabilityMaxTrials      = 1_000_000
	reliabilityMaxFirst       = 1_000_000_000
	reliabilityMaxParallel    = 16
	reliabilityMaxDuration    = 24 * time.Hour
	reliabilityDefaultSeed    = 1
	reliabilityDefaultWorkers = 2
	// The default stays below go test's own default -timeout of 10m.
	reliabilityDefaultDuration = 8 * time.Minute
	// reliabilityStopMargin is left before go test's -timeout for running
	// trials to end and for the report to be written. A trial has 45s, or
	// 90s when it restarts the controller.
	reliabilityStopMargin = 2 * time.Minute
)

type reliabilityConfig struct {
	Seed        uint64
	First       int
	Trials      int
	Parallel    int
	MaxDuration time.Duration
	Scenario    string
	Report      string
	Revision    string
	Smoke       bool
	scenarios   []string
}

// parseReliabilityConfig reads the run settings through getenv and checks
// them against their bounds.
func parseReliabilityConfig(getenv func(string) string, scenarios []string) (reliabilityConfig, error) {
	c := reliabilityConfig{Report: getenv(reliabilityReportEnv), Revision: getenv(reliabilityRevisionEnv), scenarios: scenarios}
	var err error
	if c.Seed, err = reliabilitySeed(getenv(reliabilitySeedEnv)); err != nil {
		return c, err
	}
	ints := []struct {
		target        *int
		name          string
		fallback, max int
		min           int
	}{
		{&c.Trials, reliabilityTrialsEnv, 0, reliabilityMaxTrials, 1},
		{&c.First, reliabilityFirstEnv, 0, reliabilityMaxFirst, 0},
		{&c.Parallel, reliabilityParallelEnv, reliabilityDefaultWorkers, reliabilityMaxParallel, 1},
	}
	for _, field := range ints {
		if *field.target, err = reliabilityInt(getenv(field.name), field.name, field.fallback, field.min, field.max); err != nil {
			return c, err
		}
	}
	if c.MaxDuration, err = reliabilityDuration(getenv(reliabilityDurationEnv)); err != nil {
		return c, err
	}
	if c.Scenario, err = reliabilityScenarioFilter(getenv(reliabilityScenarioEnv), scenarios); err != nil {
		return c, err
	}
	if c.Report != "" && !filepath.IsAbs(c.Report) {
		return c, fmt.Errorf("%s must be an absolute path, got %q", reliabilityReportEnv, c.Report)
	}
	c.Smoke = c.Trials == 0
	if c.Smoke {
		c.Trials = len(scenarios)
	}
	return c, nil
}

func reliabilitySeed(raw string) (uint64, error) {
	if raw == "" {
		return reliabilityDefaultSeed, nil
	}
	seed, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be an unsigned 64-bit integer, got %q", reliabilitySeedEnv, raw)
	}
	return seed, nil
}

func reliabilityInt(raw, name string, fallback, low, high int) (int, error) {
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < low || value > high {
		return 0, fmt.Errorf("%s must be an integer from %d to %d, got %q", name, low, high, raw)
	}
	return value, nil
}

func reliabilityDuration(raw string) (time.Duration, error) {
	if raw == "" {
		return reliabilityDefaultDuration, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value < time.Second || value > reliabilityMaxDuration {
		return 0, fmt.Errorf("%s must be a duration from 1s to %s, got %q", reliabilityDurationEnv, reliabilityMaxDuration, raw)
	}
	return value, nil
}

func reliabilityScenarioFilter(raw string, scenarios []string) (string, error) {
	if raw == "" || slices.Contains(scenarios, raw) {
		return raw, nil
	}
	return "", fmt.Errorf("%s %q is not one of: %s", reliabilityScenarioEnv, raw, strings.Join(scenarios, ", "))
}

// reliabilityStop is when the run stops starting trials: after its maximum
// duration, and for a long run early enough before go test's own deadline
// to end the running trials and keep the report.
func reliabilityStop(testDeadline func() (time.Time, bool), started time.Time, c reliabilityConfig) time.Time {
	stop := started.Add(c.MaxDuration)
	deadline, ok := testDeadline()
	if c.Smoke || !ok {
		return stop
	}
	if last := deadline.Add(-reliabilityStopMargin); last.Before(stop) {
		return last
	}
	return stop
}

// trial returns the scenario and the random source of trial index. Both
// depend only on the seed and the index, so a trial is reproduced alone by
// running from its index, whatever ran before it or beside it.
func (c reliabilityConfig) trial(index int) (string, *rand.Rand) {
	scenario := c.Scenario
	if scenario == "" {
		scenario = c.scenarios[index%len(c.scenarios)]
	}
	return scenario, simulation.NewRand(reliabilityTrialSeed(c.Seed, index))
}

// reliabilityTrialSeed mixes the run seed with the trial index (SplitMix64),
// so neighbouring trials do not draw correlated parameters.
func reliabilityTrialSeed(seed uint64, index int) uint64 {
	z := seed + uint64(index+1)*0x9e3779b97f4a7c15
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// repro is the command that reruns trial index alone.
func (c reliabilityConfig) repro(index int, scenario string) string {
	return fmt.Sprintf("%s=%d %s=%d %s=1 %s=%s go test ./internal/controllerruntime -run '^TestLifecycleReliability$' -count=1 -v",
		reliabilitySeedEnv, c.Seed, reliabilityFirstEnv, index, reliabilityTrialsEnv, reliabilityScenarioEnv, scenario)
}
