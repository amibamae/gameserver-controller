package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// MockStore is a simple in-memory store for integration tests.
// It implements the OperationStore and LogicalServerRepository interfaces.
type MockStore struct {
	sync.RWMutex
	operations map[string]StoredOperation
	servers    map[string]StoredLogicalServer
	metadata   map[string]string
}

var _ OperationStore = (*MockStore)(nil)
var _ LogicalServerRepository = (*MockStore)(nil)

// NewMemStore creates an in-memory mock store for testing.
func NewMemStore(t testing.TB) (*MockStore, error) {
	t.Helper()
	return &MockStore{
		operations: make(map[string]StoredOperation),
		servers:    make(map[string]StoredLogicalServer),
		metadata:   make(map[string]string),
	}, nil
}

// AcceptOperation implements OperationStore.
func (m *MockStore) AcceptOperation(record OperationRecord, proof IdempotencyProof, lockScopes []string) (StoredOperation, bool, error) {
	m.Lock()
	defer m.Unlock()

	_, ok := m.operations[record.OperationID]
	if ok {
		return StoredOperation{}, false, errors.New("operation already exists")
	}

	// Note: Status field is not strictly required by the interface for tests
	m.operations[record.OperationID] = StoredOperation{
		Revision: 1,
		Record:   record,
	}

	for _, scope := range lockScopes {
		if err := m.acquireLock(scope, record.OperationID); err != nil {
			return StoredOperation{}, false, err
		}
	}

	return m.operations[record.OperationID], true, nil
}

// GetOperation implements OperationStore.
func (m *MockStore) GetOperation(operationID string) (StoredOperation, error) {
	m.RLock()
	defer m.RUnlock()
	op, ok := m.operations[operationID]
	if !ok {
		return StoredOperation{}, errors.New("operation not found")
	}
	return op, nil
}

// UpdateOperation implements OperationStore.
func (m *MockStore) UpdateOperation(expectedRevision uint64, record OperationRecord) (StoredOperation, error) {
	m.Lock()
	defer m.Unlock()

	op, ok := m.operations[record.OperationID]
	if !ok {
		return StoredOperation{}, errors.New("operation not found")
	}

	if op.Revision != expectedRevision {
		return StoredOperation{}, fmt.Errorf("operation record has wrong revision: want %d, got %d", expectedRevision, op.Revision)
	}

	record.UpdatedAt = time.Now()
	op.Record = record
	op.Revision++
	m.operations[record.OperationID] = op

	return op, nil
}

// ListRecoverableOperations implements OperationStore.
func (m *MockStore) ListRecoverableOperations() ([]StoredOperation, error) {
	m.RLock()
	defer m.RUnlock()

	result := make([]StoredOperation, 0, len(m.operations))
	for _, op := range m.operations {
		if op.Record.Status == protocolstate.OperationPending || op.Record.Status == protocolstate.OperationRunning {
			result = append(result, op)
		}
	}
	return result, nil
}

// GetResourceLock implements OperationStore.
func (m *MockStore) GetResourceLock(scope string) (ResourceLock, error) {
	m.RLock()
	defer m.RUnlock()

	lock, ok := m.metadata[scope]
	if !ok {
		return ResourceLock{}, errors.New("lock not found")
	}

	return parseResourceLock(lock), nil
}

// ListResourceLocks implements OperationStore.
func (m *MockStore) ListResourceLocks() ([]ResourceLock, error) {
	m.RLock()
	defer m.RUnlock()

	result := make([]ResourceLock, 0, len(m.metadata))
	for _, lock := range m.metadata {
		result = append(result, parseResourceLock(lock))
	}
	return result, nil
}

// Close implements OperationStore.
func (m *MockStore) Close() error {
	m.RWMutex.Lock()
	defer m.RWMutex.Unlock()
	return nil
}

// CreateLogicalServer creates a logical server record for testing.
func (m *MockStore) CreateLogicalServer(envID, serverID string, server LogicalServer) error {
	m.Lock()
	defer m.Unlock()

	key := fmt.Sprintf("%s:%s", envID, serverID)
	if _, ok := m.servers[key]; ok {
		return errors.New("logical server already exists")
	}

	server.EnvironmentID = envID
	server.ServerID = serverID
	m.servers[key] = StoredLogicalServer{
		Record:   server,
		Revision: 1,
	}
	return nil
}

// GetLogicalServer implements LogicalServerRepository.
func (m *MockStore) GetLogicalServer(environmentID, serverID string) (StoredLogicalServer, error) {
	m.RLock()
	defer m.RUnlock()

	key := fmt.Sprintf("%s:%s", environmentID, serverID)
	server, ok := m.servers[key]
	if !ok {
		return StoredLogicalServer{}, errors.New("logical server not found")
	}
	return server, nil
}

// ListLogicalServers implements LogicalServerRepository.
func (m *MockStore) ListLogicalServers() ([]StoredLogicalServer, error) {
	m.RLock()
	defer m.RUnlock()

	result := make([]StoredLogicalServer, 0, len(m.servers))
	for _, server := range m.servers {
		result = append(result, server)
	}
	return result, nil
}

// acquireLock acquires a resource lock.
func (m *MockStore) acquireLock(scope string, operationID string) error {
	metadataKey := fmt.Sprintf("lock:%s", scope)
	if _, ok := m.metadata[metadataKey]; ok {
		return errors.New("resource already locked")
	}

	lock := ResourceLock{
		Scope:       scope,
		OperationID: operationID,
	}
	metadata, _ := json.Marshal(lock)
	m.metadata[metadataKey] = string(metadata)
	return nil
}

// parseResourceLock parses a resource lock from metadata.
func parseResourceLock(metadata string) ResourceLock {
	var lock ResourceLock
	if err := json.Unmarshal([]byte(metadata), &lock); err != nil {
		return ResourceLock{}
	}
	return lock
}

var _ LifecycleOperationStore = (*MockStore)(nil)

// UpdateOperationAndLogicalServer implements LifecycleOperationStore.
// For testing, this provides a simplified in-memory implementation that
// performs basic validation without durable transaction support.
func (m *MockStore) UpdateOperationAndLogicalServer(expectedOperationRevision uint64, operation OperationRecord, expectedServerRevision uint64, server LogicalServer) (StoredOperation, StoredLogicalServer, error) {
	m.Lock()
	defer m.Unlock()

	// Basic validation: operation type must be server.* and not server.define
	if strings.HasPrefix(operation.OperationType, "server.") && operation.OperationType != "server.define" {
		// Validate that we have a target
		if operation.Target.ServerID == "" || operation.Target.EnvironmentID == "" {
			return StoredOperation{}, StoredLogicalServer{}, fmt.Errorf("operation target is required for lifecycle commit")
		}

		// Update the operation record
		op, ok := m.operations[operation.OperationID]
		if !ok {
			return StoredOperation{}, StoredLogicalServer{}, fmt.Errorf("operation not found: %s", operation.OperationID)
		}

		// Check revision
		if op.Revision != expectedOperationRevision {
			return StoredOperation{}, StoredLogicalServer{}, fmt.Errorf("operation has wrong revision: want %d, got %d", expectedOperationRevision, op.Revision)
		}

		// Update the operation record with new data
		operation.UpdatedAt = time.Now()
		op.Record = operation
		op.Revision++
		m.operations[operation.OperationID] = op

		// Update or create the logical server
		key := fmt.Sprintf("%s:%s", operation.Target.EnvironmentID, operation.Target.ServerID)
		var storedServer StoredLogicalServer
		var exists bool
		if existing, ok := m.servers[key]; ok {
			storedServer = existing
			exists = true
		} else {
			// For tests, we create a new server record with minimal fields
			server.UpdatedAt = operation.UpdatedAt
			storedServer = StoredLogicalServer{Revision: 1, Record: server}
			m.servers[key] = storedServer
			exists = true
		}

		if !exists {
			return StoredOperation{}, StoredLogicalServer{}, fmt.Errorf("logical server not found: %s", key)
		}

		storedServer.Record = server
		storedServer.Revision++
		m.servers[key] = storedServer

		return op, storedServer, nil
	}

	// Non-lifecycle operations should not use this path
	return StoredOperation{}, StoredLogicalServer{}, fmt.Errorf("only mutating server operations may update lifecycle")
}
