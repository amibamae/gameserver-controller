package config

import "time"

// BackupStaging is the controller-private directory where backup streams are
// staged and verified before the controller records a backup. Required when
// any server sets lifecycle.reference.backup.
type BackupStaging struct {
	Path             string `yaml:"path"`
	MaxStagingBytes  int64  `yaml:"max_staging_bytes"`
	TransferLifetime string `yaml:"transfer_lifetime"`
	ArtifactLifetime string `yaml:"artifact_lifetime"`
}

// maxBackupTransferLifetime matches the stream broker's bound on one issued
// stream reference.
const maxBackupTransferLifetime = 5 * time.Minute

// Configured reports whether any backup staging setting is present.
func (s BackupStaging) Configured() bool {
	return s != BackupStaging{}
}

// Lifetimes returns the parsed transfer and artifact lifetimes. Call it only
// after validation has accepted the block.
func (s BackupStaging) Lifetimes() (transfer, artifact time.Duration, err error) {
	transfer, err = time.ParseDuration(s.TransferLifetime)
	if err != nil {
		return 0, 0, err
	}
	artifact, err = time.ParseDuration(s.ArtifactLifetime)
	return transfer, artifact, err
}

// ResolvePath returns the staging path, resolved against the directory of the
// configuration file when it is relative.
func (s BackupStaging) ResolvePath(configFile string) string {
	return ResolveStateStorePath(configFile, s.Path)
}

func validateBackupStaging(problems *[]string, staging BackupStaging, required bool) {
	if !staging.Configured() {
		requireConfig(problems, !required, "controller.backup_staging is required when a server sets lifecycle.reference.backup")
		return
	}
	requireConfig(problems, localConfigPath(staging.Path), "controller.backup_staging.path must be a non-empty local path")
	requireConfig(problems, staging.MaxStagingBytes > 0 && staging.MaxStagingBytes <= maxJSONSafeInteger,
		"controller.backup_staging.max_staging_bytes must be 1-9007199254740991")
	transfer, artifact, err := staging.Lifetimes()
	requireConfig(problems, err == nil && validBackupLifetimes(transfer, artifact),
		"controller.backup_staging lifetimes must be durations with transfer_lifetime 1ns-5m and artifact_lifetime at least transfer_lifetime")
}

func validBackupLifetimes(transfer, artifact time.Duration) bool {
	return transfer > 0 && transfer <= maxBackupTransferLifetime && artifact >= transfer
}

func referenceBackupConfigured(servers []ServerProfile) bool {
	for _, server := range servers {
		if server.Lifecycle.Reference != nil && server.Lifecycle.Reference.Backup != nil {
			return true
		}
	}
	return false
}
