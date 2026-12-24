package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// ErrStoreInUse reports a database another process holds open.
var ErrStoreInUse = errors.New("operation store is in use by another process")

// SnapshotContents describes a state database that passed InspectSnapshot.
type SnapshotContents struct {
	SchemaVersion        string `json:"store_schema_version"`
	Operations           int    `json:"operations"`
	UnfinishedOperations int    `json:"unfinished_operations"`
}

// WriteSnapshot copies the database at path to w from one transaction. It
// never changes the database, and refuses one that a controller has open.
func WriteSnapshot(path string, w io.Writer) error {
	return viewOffline(path, func(tx *bolt.Tx) error {
		if _, err := tx.WriteTo(w); err != nil {
			return fmt.Errorf("copy operation store: %w", err)
		}
		return nil
	})
}

// InspectSnapshot checks that path is a complete current-schema database: its
// pages are consistent, its recovery indexes agree and every operation
// decodes.
func InspectSnapshot(path string) (SnapshotContents, error) {
	contents := SnapshotContents{SchemaVersion: databaseSchema}
	err := viewOffline(path, func(tx *bolt.Tx) error {
		if err := checkDatabase(tx); err != nil {
			return err
		}
		return tx.Bucket(operationsBucket).ForEach(func(_, value []byte) error {
			stored, err := decodeEnvelope(value)
			if err != nil {
				return err
			}
			contents.Operations++
			if !protocolstate.IsTerminalOperation(stored.Record.Status) {
				contents.UnfinishedOperations++
			}
			return nil
		})
	})
	if err != nil {
		return SnapshotContents{}, err
	}
	return contents, nil
}

// viewOffline runs view in one read-only transaction of the database at path.
// A panic while reading is reported as corruption. That is best effort: bbolt
// checks pages in its own goroutine, and badly damaged pages can still crash or
// hang the process there. Neither ever counts as a valid database.
func viewOffline(path string, view func(*bolt.Tx) error) (err error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
	if errors.Is(err, bolterrors.ErrTimeout) {
		return ErrStoreInUse
	}
	if err != nil {
		return fmt.Errorf("open read-only operation store: %w", err)
	}
	defer func() {
		if cause := recover(); cause != nil {
			err = fmt.Errorf("%w: unreadable page: %v", ErrCorruptStore, cause)
		}
		err = errors.Join(err, db.Close())
	}()
	return db.View(view)
}

// checkDatabase checks the pages first: the later checks read through them.
func checkDatabase(tx *bolt.Tx) error {
	for _, check := range []func(*bolt.Tx) error{checkPages, validateReadOnlySchema, verifyRecoveryIndexes} {
		if err := check(tx); err != nil {
			return err
		}
	}
	return nil
}

// checkPages reports the first page error. It reads the channel to its end:
// bbolt must finish the check before the transaction closes.
func checkPages(tx *bolt.Tx) error {
	var first error
	for err := range tx.Check() {
		if first == nil {
			first = fmt.Errorf("%w: %v", ErrCorruptStore, err)
		}
	}
	return first
}

// ReadSnapshot reads a binary snapshot from srcPath to destPath. The source file
// must contain a complete bbolt backend data file (both blocks and metadata).
// After restore, the database is verified with InspectSnapshot to confirm it's functional.
func ReadSnapshot(srcPath, destPath string) error {
	// Create parent directory if needed
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return fmt.Errorf("create restore directory: %w", err)
	}

	// Open source snapshot for reading
	srcFile, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open snapshot file: %w", err)
	}
	defer srcFile.Close()

	// Create a temporary file to write the restored data
	tmpPath := destPath + ".tmp"
	tmpFile, err := os.Create(tmpPath)
	if err != nil {
		return fmt.Errorf("create temp restore file: %w", err)
	}
	defer tmpFile.Close()
	defer func() {
		// Clean up temp file on error
		if err != nil {
			os.Remove(tmpPath)
		}
	}()

	// Copy bytes from source to temp file
	if _, err := io.Copy(tmpFile, srcFile); err != nil {
		return fmt.Errorf("copy snapshot data: %w", err)
	}

	// Atomically rename the temp file to the final destination
	if err := os.Rename(tmpPath, destPath); err != nil {
		return fmt.Errorf("rename restored snapshot: %w", err)
	}

	// Verify the restored database is readable
	if _, err := InspectSnapshot(destPath); err != nil {
		return fmt.Errorf("verify restored snapshot integrity: %w", err)
	}

	return nil
}
