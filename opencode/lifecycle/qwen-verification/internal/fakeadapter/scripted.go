// Package fakeadapter provides scripted in-process adapters for controller tests.
// It performs no network, process, or provider calls.
//
// TEST HARNESS: for tests only. Production code must not import this package.
// See docs/TEST_HARNESSES.md.
package fakeadapter

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

type Reply struct {
	Outcome    adapter.Outcome
	Output     json.RawMessage
	ObservedAt time.Time
}

type Scripted struct {
	mu         sync.Mutex
	descriptor adapter.Descriptor
	scripts    map[string][]Reply
	next       map[string]int
	calls      []adapter.InvokeRequest
}

func New(descriptor adapter.Descriptor) *Scripted {
	return &Scripted{
		descriptor: descriptor,
		scripts:    make(map[string][]Reply),
		next:       make(map[string]int),
		calls:      make([]adapter.InvokeRequest, 0),
	}
}

// Descriptor returns the adapter descriptor for this scripted implementation.
func (s *Scripted) Descriptor() adapter.Descriptor {
	return s.descriptor
}

// SetScript queues a response for a capability. Multiple calls record multiple responses
// in order; they are consumed on each adapter call to that capability.
func (s *Scripted) SetScript(capability string, reply Reply) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.scripts[capability]; !exists {
		s.scripts[capability] = make([]Reply, 0)
	}
	s.scripts[capability] = append(s.scripts[capability], reply)
	s.next[capability]++
	return nil
}

// popScript retrieves and removes the next response for a capability.
func (s *Scripted) popScript(capability string) (Reply, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	replies := s.scripts[capability]
	idx := s.next[capability]
	if idx >= len(replies) {
		return Reply{}, nil
	}
	reply := replies[idx]
	s.scripts[capability] = append(replies[:idx], replies[idx+1:]...)
	s.calls = append(s.calls, adapter.InvokeRequest{
		Params: adapter.InvokeParams{
			Capability: capability,
		},
	})
	s.next[capability]++
	return reply, nil
}

// Calls returns all adapter calls made through this scripted adapter.
func (s *Scripted) Calls() []adapter.InvokeRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]adapter.InvokeRequest, len(s.calls))
	copy(result, s.calls)
	return result
}

// NewError creates a wrapped error for adapter invocation failures.
func NewError(code int, message string) error {
	return &fakeError{code: code, message: message}
}

type fakeError struct {
	code    int
	message string
}

func (e *fakeError) Error() string   { return e.message }
func (e *fakeError) Code() int       { return e.code }
func (e *fakeError) Message() string { return e.message }

// Invoke implements adapter.Implementation interface. We script responses here rather than making
// real provider calls - this is test harness only.
func (s *Scripted) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Look for a scripted response for the invoked method
	method := request.Method

	// Check if we have scripted responses for this method
	if replies, exists := s.scripts[method]; exists && len(replies) > 0 {
		reply := replies[0]
		s.scripts[method] = replies[1:] // Consume one response

		response := adapter.InvokeResponse{
			JSONRPC: "2.0",
			ID:      request.ID,
			Result: adapter.InvokeResult{
				Outcome:    reply.Outcome,
				ObservedAt: time.Now(),
			},
		}

		if len(reply.Output) > 0 {
			response.Result.Output = reply.Output
		}

		return response, nil
	}

	// No scripted response - return default empty response
	return adapter.InvokeResponse{
		JSONRPC: "2.0",
		ID:      request.ID,
		Result: adapter.InvokeResult{
			Outcome:    adapter.OutcomeUnknown,
			ObservedAt: time.Now(),
		},
	}, nil
}

func cloneDescriptor(value adapter.Descriptor) adapter.Descriptor {
	capabilities := make([]adapter.Capability, len(value.Capabilities))
	for i, capability := range value.Capabilities {
		capabilities[i] = capability
	}
	return adapter.Descriptor{
		AdapterID:             value.AdapterID,
		Category:              value.Category,
		DisplayName:           value.DisplayName,
		ImplementationVersion: value.ImplementationVersion,
		ProtocolVersions:      copyStringSlice(value.ProtocolVersions),
		ContractVersions:      copyStringSlice(value.ContractVersions),
		RequiredPermissions:   value.RequiredPermissions,
		Capabilities:          capabilities,
	}
}

func copyStringSlice(original []string) []string {
	if original == nil {
		return nil
	}
	values := make([]string, len(original))
	copy(values, original)
	return values
}

func cloneRequest(value adapter.InvokeRequest) adapter.InvokeRequest {
	value.Params.Input = append(json.RawMessage(nil), value.Params.Input...)
	return value
}

func cloneSecretRefs(values []adapter.SecretReference) []adapter.SecretReference {
	if values == nil {
		return nil
	}
	cloned := make([]adapter.SecretReference, len(values))
	copy(cloned, values)
	for index := range cloned {
		cloned[index].PermissionScope = cloneSlice(values[index].PermissionScope)
	}
	return cloned
}

func cloneReplies(values []Reply) []Reply {
	cloned := make([]Reply, len(values))
	for i, value := range values {
		input := append(json.RawMessage(nil), value.Output...)
		cloned[i] = Reply{
			Outcome:    value.Outcome,
			Output:     input,
			ObservedAt: value.ObservedAt,
		}
	}
	return cloned
}

func cloneSlice[T any](value []T) []T {
	if value == nil {
		return nil
	}
	result := make([]T, len(value))
	copy(result, value)
	return result
}

// Clone returns a copy of the scripted adapter.
func (s *Scripted) Clone() Scripted {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Scripted{
		descriptor: cloneDescriptor(s.descriptor),
		scripts:    make(map[string][]Reply, len(s.scripts)),
		next:       make(map[string]int, len(s.next)),
		calls:      append([]adapter.InvokeRequest(nil), s.calls...),
	}
}
