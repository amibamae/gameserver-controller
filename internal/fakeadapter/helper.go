// Package fakeadapter provides scripted in-process adapters for controller tests.
// It performs no network, process, or provider calls.
//
// TEST HARNESS: for tests only. Production code must not import this package.
// See docs/TEST_HARNESSES.md.
package fakeadapter

import (
	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// NewFakeExecutionDescriptor creates a descriptor for a fake execution adapter used in integration tests.
func NewFakeExecutionDescriptor() adapter.Descriptor {
	return adapter.Descriptor{
		AdapterID:             "fake-execution",
		Category:              adapter.CategoryExecution,
		DisplayName:           "Fake Execution (TEST HARNESS)",
		ImplementationVersion: "test-1",
		ProtocolVersions:      []string{"0.21.0-draft"},
		ContractVersions:      []string{"1"},
		RequiredPermissions:   []string{},
		Capabilities: []adapter.Capability{
			{Name: "execution.fake.create_instance", Version: "1", Mutating: true},
			{Name: "execution.fake.start", Version: "1", Mutating: false},
			{Name: "execution.fake.stop", Version: "1", Mutating: false},
			{Name: "execution.fake.heartbeat", Version: "1", Mutating: false},
		},
	}
}
