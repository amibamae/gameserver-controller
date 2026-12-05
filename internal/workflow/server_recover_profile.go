package workflow

import (
	"errors"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// recoverProfileRule is one check of a trusted recovery profile with the
// error it reports.
type recoverProfileRule struct {
	valid   func(store.LogicalServer, ServerRecoverProfile) bool
	message string
}

// recoverProfileRules are checked in order after the shared start-profile
// checks of release, unit and readiness check set.
var recoverProfileRules = []recoverProfileRule{
	{recoverProfileNamesServerAdapters, "trusted recovery profile must name the server's configured game and execution adapters"},
	{recoverProfileNamesProxy, "trusted recovery profile must name a proxy adapter and backend"},
	{recoverProfileRestartsSystemdUnit, "trusted recovery profile must restart a systemd-unit"},
	{recoverProfileHealthChecksBounded, "trusted recovery profile must select 1 to 64 distinct health checks"},
	{recoverProfileGraceBounded, "trusted recovery profile grace period must be between 1 and 3600 seconds"},
	{recoverProfileBudgetValid, "trusted recovery profile must declare a retry budget of 1 to 10 attempts in a positive window of at most 7 days, with a cooldown no longer than the window"},
}

// validateRecoverProfile requires the profile to name the server's exact
// adapters, a proxy backend, a systemd unit, bounded health checks, a
// bounded graceful-restart period and a valid retry budget.
func validateRecoverProfile(server store.LogicalServer, profile ServerRecoverProfile) error {
	if err := validateStartProfile(server, profile.startProfile()); err != nil {
		return err
	}
	for _, rule := range recoverProfileRules {
		if !rule.valid(server, profile) {
			return errors.New(rule.message)
		}
	}
	return nil
}

func recoverProfileNamesServerAdapters(server store.LogicalServer, profile ServerRecoverProfile) bool {
	return profile.GameAdapterID == server.GameAdapterID && profile.ExecutionAdapterID == server.ExecutionAdapterID
}

func recoverProfileNamesProxy(_ store.LogicalServer, profile ServerRecoverProfile) bool {
	return boundedProfileID(profile.ProxyAdapterID, 200) && boundedProfileID(profile.BackendID, 200)
}

func recoverProfileRestartsSystemdUnit(server store.LogicalServer, profile ServerRecoverProfile) bool {
	ref, bound := decodeBoundUnitRef(profile.UnitRef, server)
	return bound && ref.ResourceKind == "systemd-unit"
}

func recoverProfileHealthChecksBounded(_ store.LogicalServer, profile ServerRecoverProfile) bool {
	if len(profile.HealthCheckIDs) == 0 || len(profile.HealthCheckIDs) > 64 {
		return false
	}
	seen := make(map[string]bool, len(profile.HealthCheckIDs))
	for _, id := range profile.HealthCheckIDs {
		if id == "" || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func recoverProfileGraceBounded(_ store.LogicalServer, profile ServerRecoverProfile) bool {
	return profile.GracePeriodSeconds >= 1 && profile.GracePeriodSeconds <= 3600
}

func recoverProfileBudgetValid(_ store.LogicalServer, profile ServerRecoverProfile) bool {
	return profile.Budget.Valid()
}
