package config

// ReferenceRestore enables server.restore for a reference server. Restore
// reads the objects of a verified backup taken with the server's backup
// profile, so it requires Backup. The check IDs are the game checks the
// compatibility step and the restore step must each report.
type ReferenceRestore struct {
	CompatibilityCheckIDs []string `yaml:"compatibility_check_ids"`
	RestoreCheckIDs       []string `yaml:"restore_check_ids"`
}

func validateReferenceRestore(problems *[]string, label string, profile *ReferenceLifecycle) {
	if profile.Restore == nil {
		return
	}
	requireConfig(problems, profile.Backup != nil, label+".restore requires backup")
	validateReferenceCheckIDs(problems, label+".restore.compatibility_check_ids", profile.Restore.CompatibilityCheckIDs)
	validateReferenceCheckIDs(problems, label+".restore.restore_check_ids", profile.Restore.RestoreCheckIDs)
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
