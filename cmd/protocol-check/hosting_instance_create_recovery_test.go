package main

import "testing"

// TestHasExactRecoveryInstanceRefusesIncompleteEvidence covers the guards
// that the published create-recovery fixture does not reach: a create step
// without an adapter, and a match without an external ID or of another kind.
func TestHasExactRecoveryInstanceRefusesIncompleteEvidence(t *testing.T) {
	scope := recoveryScope{adapterID: "hosting.example", environmentID: "staging"}
	match := func(kind, externalID, state string) []any {
		return []any{map[string]any{
			"instance_ref": map[string]any{"adapter_id": "hosting.example", "environment_id": "staging", "resource_kind": kind, "external_id": externalID},
			"state":        state,
		}}
	}
	cases := []struct {
		name    string
		matches []any
		scope   recoveryScope
		want    bool
	}{
		{"exact active match", match("instance", "vm-one", "active"), scope, true},
		{"exact stopped match", match("instance", "vm-one", "stopped"), scope, true},
		{"create step without adapter", match("instance", "vm-one", "active"), recoveryScope{environmentID: "staging"}, false},
		{"match without external ID", match("instance", "", "active"), scope, false},
		{"match of another kind", match("volume", "vm-one", "active"), scope, false},
		{"match in another environment", match("instance", "vm-one", "active"), recoveryScope{adapterID: "hosting.example", environmentID: "production"}, false},
		{"match in unknown state", match("instance", "vm-one", "unknown"), scope, false},
	}
	for _, c := range cases {
		if got := hasExactRecoveryInstance(c.matches, c.scope); got != c.want {
			t.Errorf("%s: hasExactRecoveryInstance = %v, want %v", c.name, got, c.want)
		}
	}
}
