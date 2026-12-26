package config

import (
	"regexp"
	"time"
)

// ReferenceRecover enables server.recover, the in-place restart of an
// unhealthy game on its existing instance. Recovery drains and re-registers
// the server's proxy backend, so the server must use join mode proxy with
// exactly one backend. It is off by default.
type ReferenceRecover struct {
	// HealthCheckIDs are the game health checks whose result decides whether
	// recovery is needed.
	HealthCheckIDs []string `yaml:"health_check_ids"`
	// GracePeriodSeconds bounds the clean stop before the restart.
	GracePeriodSeconds int64 `yaml:"grace_period_seconds"`
	// MaxAttempts limits recoveries within Window, and Cooldown separates two
	// of them. Both are durations such as "6h".
	MaxAttempts int    `yaml:"max_attempts"`
	Window      string `yaml:"window"`
	Cooldown    string `yaml:"cooldown"`
}

const (
	maxRecoverHealthChecks = 64
	maxRecoverAttempts     = 10
	maxRecoverWindow       = 7 * 24 * time.Hour
	// maxRecoverGraceSeconds leaves time within the 15-minute readiness
	// assertion, which starts at planning, to save the game before the stop
	// and to check readiness after it.
	maxRecoverGraceSeconds = 600
)

// recoverHealthCheckID is the protocol's game health check ID format.
var recoverHealthCheckID = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,159}$`)

// Durations returns the parsed window and cooldown.
func (r ReferenceRecover) Durations() (window, cooldown time.Duration, err error) {
	if window, err = time.ParseDuration(r.Window); err != nil {
		return 0, 0, err
	}
	if cooldown, err = time.ParseDuration(r.Cooldown); err != nil {
		return 0, 0, err
	}
	return window, cooldown, nil
}

func validateReferenceRecover(problems *[]string, label string, recovery *ReferenceRecover) {
	if recovery == nil {
		return
	}
	validateRecoverHealthChecks(problems, label+".health_check_ids", recovery.HealthCheckIDs)
	graceBounded := recovery.GracePeriodSeconds >= 1 && recovery.GracePeriodSeconds <= maxRecoverGraceSeconds
	requireConfig(problems, graceBounded, label+".grace_period_seconds must be 1-600")
	requireConfig(problems, countInRange(recovery.MaxAttempts, maxRecoverAttempts), label+".max_attempts must be 1-10")
	window, cooldown, err := recovery.Durations()
	if err != nil {
		requireConfig(problems, false, label+".window and .cooldown must be durations such as 6h or 30m")
		return
	}
	requireConfig(problems, window > 0 && window <= maxRecoverWindow, label+".window must be greater than zero and at most 168h")
	requireConfig(problems, cooldown >= 0 && cooldown <= window, label+".cooldown must not be negative or longer than window")
}

func validateRecoverHealthChecks(problems *[]string, label string, ids []string) {
	seen := make(map[string]bool, len(ids))
	valid, unique := true, true
	for _, id := range ids {
		valid = valid && recoverHealthCheckID.MatchString(id)
		unique = unique && !seen[id]
		seen[id] = true
	}
	requireConfig(problems, countInRange(len(ids), maxRecoverHealthChecks), label+" must list 1-64 check IDs")
	requireConfig(problems, valid, label+" entries must be 1-160 lower-case letters, digits, dots, underscores or hyphens, starting with a letter")
	requireConfig(problems, unique, label+" must not repeat a check ID")
}
