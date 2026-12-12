package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

var (
	ErrStagingAttachmentNotFound = errors.New("staging attachment not found")
	ErrStagingAttachmentConflict = errors.New("staging attachment conflict")

	stagingAttachmentsBucket   = []byte("staging_attachments")
	errStagingAttachmentReplay = errors.New("staging attachment replay")
	stagingAttachmentHost      = regexp.MustCompile("^[a-z0-9][a-z0-9.-]{0,252}$")
	stagingAttachmentDigest    = regexp.MustCompile("^[0-9a-f]{64}$")
)

// StagingAttachment records verified identity evidence for an existing staging
// guest. It confers no lifecycle authority or provider capabilities.
type StagingAttachment struct {
	ServerID                 string    `json:"server_id"`
	EnvironmentID            string    `json:"environment_id"`
	Endpoint                 string    `json:"endpoint"`
	Node                     string    `json:"node"`
	VMID                     int       `json:"vm_id"`
	VMName                   string    `json:"vm_name"`
	HostingAdapterID         string    `json:"hosting_adapter_id"`
	StorageProfile           string    `json:"storage_profile"`
	ExecutionAdapterID       string    `json:"execution_adapter_id"`
	GameAdapterID            string    `json:"game_adapter_id"`
	UnitID                   string    `json:"unit_id"`
	ReleaseID                string    `json:"release_id"`
	ReleaseDescriptionSHA256 string    `json:"release_description_sha256"`
	VerifiedAt               time.Time `json:"verified_at"`
}

// OpenBoltForStagingAttachment opens an existing, current-schema database
// dedicated to the selected environment. Its exclusive writer lock protects
// preflight checks and verification until the caller closes the store.
func OpenBoltForStagingAttachment(path, environmentID string) (*BoltStore, error) {
	if !validStagingAttachmentText(environmentID, 200) {
		return nil, fmt.Errorf("%w: invalid staging attachment environment", ErrInvalidRecord)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect staging attachment store: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, errors.New("staging attachment store requires an existing nonempty regular file")
	}
	options := bolt.Options{
		ReadOnly: true, Timeout: time.Second, NoFreelistSync: true,
		OpenFile: openExistingStagingAttachmentFile(info),
	}
	if err := inspectStagingAttachmentStore(path, environmentID, &options); err != nil {
		return nil, err
	}
	options.ReadOnly = false
	// The writable opener may otherwise extend a compact file on Windows.
	// Allow growth only after scope validation, when committing evidence.
	options.MaxSize = int(info.Size())
	db, err := openScopedStagingAttachmentDB(path, environmentID, &options)
	if err != nil {
		return nil, err
	}
	db.MaxSize = 0
	db.NoFreelistSync = false
	return &BoltStore{db: db}, nil
}

func openExistingStagingAttachmentFile(expected os.FileInfo) func(string, int, os.FileMode) (*os.File, error) {
	return func(path string, flag int, mode os.FileMode) (*os.File, error) {
		file, err := os.OpenFile(path, flag&^os.O_CREATE, mode)
		if err != nil {
			return nil, err
		}
		info, err := file.Stat()
		if err == nil && !sameStagingAttachmentFile(expected, info) {
			err = errors.New("staging attachment store changed while opening")
		}
		if err != nil {
			return nil, errors.Join(err, file.Close())
		}
		return file, nil
	}
}

func sameStagingAttachmentFile(expected, actual os.FileInfo) bool {
	return os.SameFile(expected, actual) && actual.Mode().IsRegular() && actual.Size() > 0
}

func inspectStagingAttachmentStore(path, environmentID string, options *bolt.Options) error {
	db, err := openScopedStagingAttachmentDB(path, environmentID, options)
	if err != nil {
		return err
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("close staging attachment store preflight: %w", err)
	}
	return nil
}

func openScopedStagingAttachmentDB(path, environmentID string, options *bolt.Options) (*bolt.DB, error) {
	db, err := bolt.Open(path, 0o600, options)
	if err != nil {
		return nil, fmt.Errorf("open staging attachment store: %w", err)
	}
	err = db.View(func(tx *bolt.Tx) error {
		if err := validateReadOnlySchema(tx); err != nil {
			return err
		}
		if err := requireStagingAttachmentEnvironment(tx, environmentID); err != nil {
			return err
		}
		return verifyRecoveryIndexes(tx)
	})
	if err != nil {
		return nil, closeAfterFailedOpen(db, err)
	}
	return db, nil
}

// CheckStagingAttachment checks whether the store can accept the evidence
// without persisting it. RecordStagingAttachment repeats the checks atomically.
func (s *BoltStore) CheckStagingAttachment(evidence StagingAttachment) error {
	evidence, err := prepareStagingAttachment(evidence)
	if err != nil {
		return err
	}
	return s.db.View(func(tx *bolt.Tx) error {
		_, err := checkStagingAttachmentTx(tx, evidence)
		return err
	})
}

// RecordStagingAttachment stores the first accepted evidence for this logical
// server. An exact retry returns the original record and verification time.
func (s *BoltStore) RecordStagingAttachment(evidence StagingAttachment) (StagingAttachment, error) {
	evidence, err := prepareStagingAttachment(evidence)
	if err != nil {
		return StagingAttachment{}, err
	}
	result := evidence
	err = s.db.Update(func(tx *bolt.Tx) error {
		existing, err := checkStagingAttachmentTx(tx, evidence)
		if err != nil {
			return err
		}
		if existing != nil {
			result = *existing
			return errStagingAttachmentReplay
		}
		return writeStagingAttachment(tx, evidence)
	})
	if err != nil && !errors.Is(err, errStagingAttachmentReplay) {
		return StagingAttachment{}, err
	}
	return result, nil
}

// GetStagingAttachment reads the historical identity evidence for the logical server.
func (s *BoltStore) GetStagingAttachment(environmentID, serverID string) (StagingAttachment, error) {
	var result *StagingAttachment
	err := s.db.View(func(tx *bolt.Tx) error {
		var err error
		result, err = readStagingAttachment(tx, environmentID, serverID)
		return err
	})
	if err != nil {
		return StagingAttachment{}, err
	}
	if result == nil {
		return StagingAttachment{}, ErrStagingAttachmentNotFound
	}
	return *result, nil
}

func prepareStagingAttachment(evidence StagingAttachment) (StagingAttachment, error) {
	endpoint, err := canonicalStagingAttachmentEndpoint(evidence.Endpoint)
	if err != nil {
		return StagingAttachment{}, err
	}
	evidence.Endpoint = endpoint
	evidence.VerifiedAt = evidence.VerifiedAt.UTC()
	if !validStagingAttachmentFields(evidence) {
		return StagingAttachment{}, fmt.Errorf("%w: invalid staging attachment evidence", ErrInvalidRecord)
	}
	return evidence, nil
}

func validStagingAttachmentFields(evidence StagingAttachment) bool {
	if evidence.VMID < 100 || evidence.VMID > 999999999 || !validStagingAttachmentTime(evidence.VerifiedAt) {
		return false
	}
	for _, field := range []struct {
		value string
		limit int
	}{
		{evidence.ServerID, 200}, {evidence.EnvironmentID, 200},
		{evidence.Node, 253}, {evidence.VMName, 253}, {evidence.UnitID, 255},
		{evidence.HostingAdapterID, 160}, {evidence.StorageProfile, 200},
		{evidence.ExecutionAdapterID, 160}, {evidence.GameAdapterID, 160}, {evidence.ReleaseID, 200},
	} {
		if !validStagingAttachmentText(field.value, field.limit) {
			return false
		}
	}
	return stagingAttachmentDigest.MatchString(evidence.ReleaseDescriptionSHA256)
}

func validStagingAttachmentTime(value time.Time) bool {
	return !value.IsZero() && value.Year() >= 1 && value.Year() <= 9999
}

func validStagingAttachmentText(value string, limit int) bool {
	return validIdentifier(value, limit) && value == strings.TrimSpace(value) &&
		utf8.ValidString(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}

func canonicalStagingAttachmentEndpoint(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil || !stagingAttachmentEndpointShape(raw, parsed) {
		return "", fmt.Errorf("%w: invalid staging attachment endpoint", ErrInvalidRecord)
	}
	host, err := canonicalStagingAttachmentHost(parsed.Hostname())
	if err != nil {
		return "", err
	}
	if port := parsed.Port(); port != "" {
		parsedPort, err := strconv.ParseUint(port, 10, 16)
		if err != nil || parsedPort == 0 {
			return "", fmt.Errorf("%w: invalid staging attachment endpoint", ErrInvalidRecord)
		}
		if parsedPort != 443 {
			return "https://" + net.JoinHostPort(host, strconv.FormatUint(parsedPort, 10)), nil
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "https://" + host, nil
}

func stagingAttachmentEndpointShape(raw string, parsed *url.URL) bool {
	return parsed.Scheme == "https" && parsed.User == nil && !strings.HasSuffix(parsed.Host, ":") &&
		stagingAttachmentEndpointRoot(raw, parsed)
}

func stagingAttachmentEndpointRoot(raw string, parsed *url.URL) bool {
	path := strings.TrimSuffix(parsed.Path, "/")
	return (path == "" || path == "/api2/json") && parsed.RawPath == "" &&
		!strings.ContainsAny(raw, "?#")
}

func canonicalStagingAttachmentHost(host string) (string, error) {
	if addr, err := netip.ParseAddr(host); err == nil && addr.Zone() == "" {
		return addr.String(), nil
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if !stagingAttachmentHost.MatchString(host) {
		return "", fmt.Errorf("%w: invalid staging attachment endpoint", ErrInvalidRecord)
	}
	return host, nil
}

func requireStagingAttachmentEnvironment(tx *bolt.Tx, environmentID string) error {
	if err := requireStagingAttachmentCatalogEnvironment(tx, environmentID); err != nil {
		return err
	}
	return tx.Bucket(operationsBucket).ForEach(func(key, value []byte) error {
		operation, err := decodeEnvelope(value)
		if err != nil {
			return err
		}
		if string(key) != operation.Record.OperationID {
			return fmt.Errorf("%w: operation key mismatch", ErrCorruptStore)
		}
		if operation.Record.Target.EnvironmentID != environmentID {
			return fmt.Errorf("%w: staging attachment requires a single-environment store", ErrStagingAttachmentConflict)
		}
		return nil
	})
}

func requireStagingAttachmentCatalogEnvironment(tx *bolt.Tx, environmentID string) error {
	return tx.Bucket(logicalServersBucket).ForEach(func(key, value []byte) error {
		var server StoredLogicalServer
		if err := json.Unmarshal(value, &server); err != nil {
			return fmt.Errorf("%w: invalid logical server record", ErrCorruptStore)
		}
		if server.Record.EnvironmentID != environmentID {
			return fmt.Errorf("%w: staging attachment requires a single-environment store", ErrStagingAttachmentConflict)
		}
		if server.Revision == 0 || !bytes.Equal(key, logicalServerKey(environmentID, server.Record.ServerID)) {
			return fmt.Errorf("%w: logical server key or revision mismatch", ErrCorruptStore)
		}
		return requireValidStoredServer(server.Record)
	})
}

func checkStagingAttachmentTx(tx *bolt.Tx, evidence StagingAttachment) (*StagingAttachment, error) {
	if err := requireStagingAttachmentEnvironment(tx, evidence.EnvironmentID); err != nil {
		return nil, err
	}
	if err := requireStagingAttachmentTarget(tx, evidence); err != nil {
		return nil, err
	}
	scope := LogicalServerLockScope(evidence.EnvironmentID, evidence.ServerID)
	if err := requireFreeLocks(tx, []string{scope}); err != nil {
		return nil, err
	}
	existing, err := readStagingAttachment(tx, evidence.EnvironmentID, evidence.ServerID)
	if err != nil {
		return nil, err
	}
	if existing != nil && !sameStagingAttachmentEvidence(*existing, evidence) {
		return nil, fmt.Errorf("%w: logical server already has different evidence", ErrStagingAttachmentConflict)
	}
	return existing, requireUniqueStagingVM(tx, evidence)
}

func requireStagingAttachmentTarget(tx *bolt.Tx, evidence StagingAttachment) error {
	target := OperationTarget{EnvironmentID: evidence.EnvironmentID, ServerID: evidence.ServerID}
	server, err := readLogicalServerTx(tx, target, "logical server key or revision mismatch")
	if err != nil {
		return err
	}
	record := server.Record
	if record.LifecycleState != protocolstate.ServerUnprovisioned || len(record.InstanceRef) != 0 {
		return fmt.Errorf("%w: staging attachment requires an unprovisioned logical server with no instance", ErrStagingAttachmentConflict)
	}
	if record.NetworkProfile != "" {
		return fmt.Errorf("%w: staging attachment requires a logical server with no network profile", ErrStagingAttachmentConflict)
	}
	if !stagingAttachmentProfilesMatch(record, evidence) {
		return fmt.Errorf("%w: staging attachment adapter profiles do not match the logical server", ErrStagingAttachmentConflict)
	}
	return nil
}

func stagingAttachmentProfilesMatch(server LogicalServer, evidence StagingAttachment) bool {
	return server.HostingProfile == evidence.HostingAdapterID && server.StorageProfile == evidence.StorageProfile &&
		server.ExecutionAdapterID == evidence.ExecutionAdapterID && server.GameAdapterID == evidence.GameAdapterID
}

func sameStagingAttachmentEvidence(current, next StagingAttachment) bool {
	current.VerifiedAt = next.VerifiedAt
	return current == next
}

func readStagingAttachment(tx *bolt.Tx, environmentID, serverID string) (*StagingAttachment, error) {
	bucket := tx.Bucket(stagingAttachmentsBucket)
	if bucket == nil {
		return nil, nil
	}
	key := logicalServerKey(environmentID, serverID)
	value := bucket.Get(key)
	if value == nil && bucket.Bucket(key) == nil {
		return nil, nil
	}
	decoded, err := decodeStagingAttachment(key, value)
	if err != nil {
		return nil, err
	}
	return &decoded, nil
}

func decodeStagingAttachment(key, value []byte) (StagingAttachment, error) {
	var evidence StagingAttachment
	if err := json.Unmarshal(value, &evidence); err != nil {
		return StagingAttachment{}, fmt.Errorf("%w: invalid staging attachment evidence", ErrCorruptStore)
	}
	prepared, err := prepareStagingAttachment(evidence)
	if err != nil || prepared != evidence {
		return StagingAttachment{}, fmt.Errorf("%w: invalid staging attachment evidence", ErrCorruptStore)
	}
	if !bytes.Equal(key, logicalServerKey(evidence.EnvironmentID, evidence.ServerID)) {
		return StagingAttachment{}, fmt.Errorf("%w: staging attachment key mismatch", ErrCorruptStore)
	}
	return evidence, nil
}

func requireUniqueStagingVM(tx *bolt.Tx, evidence StagingAttachment) error {
	bucket := tx.Bucket(stagingAttachmentsBucket)
	if bucket == nil {
		return nil
	}
	key := logicalServerKey(evidence.EnvironmentID, evidence.ServerID)
	return bucket.ForEach(func(otherKey, value []byte) error {
		if bytes.Equal(key, otherKey) {
			return nil
		}
		other, err := decodeStagingAttachment(otherKey, value)
		if err != nil {
			return err
		}
		// Proxmox VM IDs identify a guest across nodes in the same cluster.
		if other.Endpoint == evidence.Endpoint && other.VMID == evidence.VMID {
			return fmt.Errorf("%w: Proxmox VM is already attached", ErrStagingAttachmentConflict)
		}
		return nil
	})
}

func writeStagingAttachment(tx *bolt.Tx, evidence StagingAttachment) error {
	bucket, err := tx.CreateBucketIfNotExists(stagingAttachmentsBucket)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(evidence)
	if err != nil {
		return fmt.Errorf("encode staging attachment evidence: %w", err)
	}
	return bucket.Put(logicalServerKey(evidence.EnvironmentID, evidence.ServerID), encoded)
}
