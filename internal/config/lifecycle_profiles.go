package config

import "strings"

// ReferenceLifecycle pins the deployment choices for a server's reference
// lifecycle. The controller owns these values and checks the protocol objects
// against the relevant schemas before using them in adapter steps.
type ReferenceLifecycle struct {
	Provider            string                    `yaml:"provider"`
	CapacityGroup       string                    `yaml:"capacity_group"`
	CapacityLimit       int                       `yaml:"capacity_limit"`
	CapacityGroupLimit  int                       `yaml:"capacity_group_limit"`
	RegionID            string                    `yaml:"region_id"`
	PlanID              string                    `yaml:"plan_id"`
	OS                  map[string]any            `yaml:"os"`
	Bootstrap           map[string]any            `yaml:"bootstrap"`
	GameReleaseID       string                    `yaml:"game_release_id"`
	ReleaseChannel      string                    `yaml:"release_channel"`
	ArtifactURI         string                    `yaml:"artifact_uri"`
	ArtifactChecksum    map[string]any            `yaml:"artifact_checksum"`
	UnitID              string                    `yaml:"unit_id"`
	ExecutionProfile    string                    `yaml:"execution_profile"`
	ReadinessCheckSetID string                    `yaml:"readiness_check_set_id"`
	RequiredChecks      []ReferenceReadinessCheck `yaml:"required_checks"`
	// Backup, when set, enables server.backup with this one trusted profile.
	Backup *ReferenceBackup `yaml:"backup,omitempty"`
	// AllowDestroy enables server.destroy. Destroy needs a verified offline
	// backup of the current data generation, so it requires Backup, and each
	// destroy also needs an operator-granted approval for its exact plan.
	AllowDestroy bool `yaml:"allow_destroy,omitempty"`
	// Restore, when set, enables server.restore with these check policies.
	Restore *ReferenceRestore `yaml:"restore,omitempty"`
	// Recover, when set, enables server.recover with this one trusted policy.
	Recover *ReferenceRecover `yaml:"recover,omitempty"`
}

// ReferenceReadinessCheck identifies one required version of a game check.
type ReferenceReadinessCheck struct {
	CheckID      string `yaml:"check_id" json:"check_id"`
	CheckVersion string `yaml:"check_version" json:"check_version"`
}

func validateReferenceLifecycle(problems *[]string, label string, profile *ReferenceLifecycle) {
	if profile == nil {
		return
	}
	validateReferenceDeploymentNames(problems, label, profile)
	requireConfig(problems, profile.CapacityLimit > 0, label+".capacity_limit must be positive")
	requireConfig(problems, profile.CapacityGroupLimit > 0, label+".capacity_group_limit must be positive")
	requireConfig(problems, len(profile.OS) > 0, label+".os must be a nonempty object")
	requireConfig(problems, len(profile.Bootstrap) > 0, label+".bootstrap must be a nonempty object")
	requireConfig(problems, len(profile.ArtifactChecksum) > 0, label+".artifact_checksum must be a nonempty object")
	validateReferenceReadinessChecks(problems, label+".required_checks", profile.RequiredChecks)
	validateReferenceBackup(problems, label+".backup", profile.Backup)
	requireConfig(problems, !profile.AllowDestroy || profile.Backup != nil, label+".allow_destroy requires backup")
	validateReferenceRestore(problems, label, profile)
	validateReferenceRecover(problems, label+".recover", profile.Recover)
	requireConfig(problems, profile.Recover == nil || profile.Backup == nil, label+".recover cannot be combined with backup until proxy drain is integrated")
	requireConfig(problems, profile.Recover == nil || profile.Restore == nil, label+".recover cannot be combined with restore until proxy drain is integrated")
}

func validateReferenceDeploymentNames(problems *[]string, label string, profile *ReferenceLifecycle) {
	for name, value := range map[string]string{
		"provider": profile.Provider, "capacity_group": profile.CapacityGroup,
		"region_id": profile.RegionID, "plan_id": profile.PlanID,
		"game_release_id": profile.GameReleaseID, "release_channel": profile.ReleaseChannel,
		"artifact_uri": profile.ArtifactURI, "unit_id": profile.UnitID,
		"execution_profile": profile.ExecutionProfile, "readiness_check_set_id": profile.ReadinessCheckSetID,
	} {
		requireConfig(problems, strings.TrimSpace(value) != "", label+"."+name+" is required")
	}
}

func validateReferenceReadinessChecks(problems *[]string, label string, checks []ReferenceReadinessCheck) {
	requireConfig(problems, len(checks) > 0, label+" must contain at least one check")
	seen := make(map[ReferenceReadinessCheck]bool, len(checks))
	for _, check := range checks {
		requireConfig(problems, strings.TrimSpace(check.CheckID) != "", label+" check_id is required")
		requireConfig(problems, strings.TrimSpace(check.CheckVersion) != "", label+" check_version is required")
		requireConfig(problems, !seen[check], label+" must not repeat a check ID and version")
		seen[check] = true
	}
}
