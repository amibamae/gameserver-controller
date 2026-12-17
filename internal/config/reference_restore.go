package config

import (
	"slices"
	"time"
)

// ReferenceRestore enables server.restore for a reference server. Restore
// reads the objects of a verified backup taken with the server's backup
// profile, so it requires Backup. The check IDs are the game checks the
// compatibility step and the restore step must each report.
type ReferenceRestore struct {
	CompatibilityCheckIDs []string `yaml:"compatibility_check_ids"`
	RestoreCheckIDs       []string `yaml:"restore_check_ids"`
	// ProvisionFromBackup lets server.provision restore a destroyed server's
	// last verified backup onto a fresh host. It is off by default and allowed
	// only in a staging or testing environment.
	ProvisionFromBackup bool `yaml:"provision_from_backup,omitempty"`
}

func validateReferenceRestore(problems *[]string, label string, profile *ReferenceLifecycle) {
	if profile.Restore == nil {
		return
	}
	requireConfig(problems, profile.Backup != nil, label+".restore requires backup")
	validateReferenceCheckIDs(problems, label+".restore.compatibility_check_ids", profile.Restore.CompatibilityCheckIDs)
	validateReferenceCheckIDs(problems, label+".restore.restore_check_ids", profile.Restore.RestoreCheckIDs)
}

// minProvisionRestoreArtifactLifetime leaves room for the provider's wait of
// up to five minutes between reading a backup and restoring it.
const minProvisionRestoreArtifactLifetime = 10 * time.Minute

func (p ServerProfile) provisionsFromBackup() bool {
	reference := p.Lifecycle.Reference
	return reference != nil && reference.Restore != nil && reference.Restore.ProvisionFromBackup
}

// validateProvisionRestoreStaging refuses a staging lifetime that would
// expire verified backup bytes while the new instance is still starting.
func validateProvisionRestoreStaging(problems *[]string, staging BackupStaging, servers []ServerProfile) {
	if !slices.ContainsFunc(servers, ServerProfile.provisionsFromBackup) {
		return
	}
	if _, artifact, err := staging.Lifetimes(); err == nil {
		requireConfig(problems, artifact >= minProvisionRestoreArtifactLifetime,
			"controller.backup_staging.artifact_lifetime must be at least 10m when a server sets lifecycle.reference.restore.provision_from_backup")
	}
}

// validateProvisionFromBackup keeps provision-time restore out of production.
func validateProvisionFromBackup(problems *[]string, label string, server ServerProfile, environment Environment) {
	if !server.provisionsFromBackup() {
		return
	}
	requireConfig(problems, environment.Classification == "staging" || environment.Classification == "testing",
		label+".lifecycle.reference.restore.provision_from_backup requires a staging or testing environment")
}

func validateReferenceCheckIDs(problems *[]string, label string, ids []string) {
	seen := make(map[string]bool, len(ids))
	unique := true
	for _, id := range ids {
		requireConfig(problems, boundedConfigText(id, 200), label+" entries must be 1-200 characters")
		unique = unique && !seen[id]
		seen[id] = true
	}
	requireConfig(problems, countInRange(len(ids), maxReferenceBackupEntries), label+" must list 1-64 check IDs")
	requireConfig(problems, unique, label+" must not repeat a check ID")
}
