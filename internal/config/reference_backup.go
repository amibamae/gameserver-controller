package config

import "strings"

// ReferenceBackup pins the one offline backup profile a reference server may
// run. Release metadata comes from the signed release manifest, and the
// storage adapter is the server's configured storage adapter.
type ReferenceBackup struct {
	ProfileID        string                    `yaml:"profile_id"`
	StorageContainer string                    `yaml:"storage_container"`
	WorldFormat      string                    `yaml:"world_format"`
	DataSets         []ReferenceBackupDataSet  `yaml:"data_sets"`
	ValidationChecks []ReferenceReadinessCheck `yaml:"validation_checks"`
}

// ReferenceBackupDataSet is one persistent data set the backup captures.
// MaximumBytes bounds its capture stream before the size is known.
type ReferenceBackupDataSet struct {
	DataSetID     string   `yaml:"data_set_id"`
	RelativePaths []string `yaml:"relative_paths"`
	Required      bool     `yaml:"required"`
	MaximumBytes  int64    `yaml:"maximum_bytes"`
}

// maxReferenceBackupEntries matches the workflow's bound on data sets and
// validation checks in one backup profile.
const maxReferenceBackupEntries = 64

func validateReferenceBackup(problems *[]string, label string, backup *ReferenceBackup) {
	if backup == nil {
		return
	}
	requireConfig(problems, boundedConfigText(backup.ProfileID, 200), label+".profile_id must be 1-200 characters")
	requireConfig(problems, boundedConfigText(backup.StorageContainer, 500), label+".storage_container must be 1-500 characters")
	requireConfig(problems, len(backup.WorldFormat) <= 200, label+".world_format must be at most 200 characters")
	requireConfig(problems, countInRange(len(backup.DataSets), maxReferenceBackupEntries), label+".data_sets must list 1-64 data sets")
	seen := make(map[string]bool, len(backup.DataSets))
	for _, dataSet := range backup.DataSets {
		validateReferenceBackupDataSet(problems, label+".data_sets", dataSet)
		requireConfig(problems, !seen[dataSet.DataSetID], label+".data_sets must not repeat a data_set_id")
		seen[dataSet.DataSetID] = true
	}
	requireConfig(problems, len(backup.ValidationChecks) <= maxReferenceBackupEntries, label+".validation_checks must list at most 64 checks")
	validateReferenceReadinessChecks(problems, label+".validation_checks", backup.ValidationChecks)
}

func validateReferenceBackupDataSet(problems *[]string, label string, dataSet ReferenceBackupDataSet) {
	requireConfig(problems, boundedConfigText(dataSet.DataSetID, 200), label+" data_set_id must be 1-200 characters")
	requireConfig(problems, countInRange(len(dataSet.RelativePaths), 128), label+" relative_paths must list 1-128 paths")
	for _, path := range dataSet.RelativePaths {
		requireConfig(problems, relativeDataPath(path), label+" relative_paths must be relative paths of at most 512 bytes without empty, . or .. segments")
	}
	requireConfig(problems, dataSet.MaximumBytes > 0 && dataSet.MaximumBytes <= maxJSONSafeInteger, label+" maximum_bytes must be 1-9007199254740991")
}

// maxJSONSafeInteger is the largest integer a JSON number carries exactly.
const maxJSONSafeInteger = 9007199254740991

func boundedConfigText(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= limit
}

func countInRange(count, limit int) bool {
	return count > 0 && count <= limit
}

// relativeDataPath accepts a slash-separated path below the game data root.
func relativeDataPath(path string) bool {
	if len(path) > 512 || strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\\\x00") {
		return false
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}
