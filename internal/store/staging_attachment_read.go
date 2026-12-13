package store

import (
	"errors"

	bolt "go.etcd.io/bbolt"
)

// ReadRecordedStagingAttachment reads saved evidence from an existing database
// dedicated to environmentID. The read-only file lock protects both the scope
// check and the evidence lookup from a concurrent controller writer.
func ReadRecordedStagingAttachment(path, environmentID, serverID string) (_ StagingAttachment, resultErr error) {
	db, err := OpenBoltReadOnly(path)
	if err != nil {
		return StagingAttachment{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, db.Close()) }()
	if err := db.db.View(func(tx *bolt.Tx) error {
		return requireStagingAttachmentEnvironment(tx, environmentID)
	}); err != nil {
		return StagingAttachment{}, err
	}
	return db.GetStagingAttachment(environmentID, serverID)
}
