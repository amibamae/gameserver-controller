package main

import (
	"reflect"
	"testing"
)

// destroyBlockedFixture builds a synthetic server.destroy safety fixture for a
// stopped server on generation-002 with a verified, uploaded backup.
func destroyBlockedFixture(verified bool, backupGeneration string, consistency map[string]any) map[string]any {
	backup := map[string]any{"exists": true, "uploaded": true, "verified": verified, "data_generation_id": backupGeneration}
	for key, value := range consistency {
		backup[key] = value
	}
	return map[string]any{"initial_state": map[string]any{
		"lifecycle_state": "stopped", "data_generation_id": "generation-002",
		"data_generation_status": "known", "backup": backup,
	}}
}

func refusedDestroy(code any) map[string]any {
	return map[string]any{"accepted": false, "error_code": code, "provider_destroy_calls": 0, "logical_server_state": "stopped"}
}

func TestEvaluateSafetyDestroyBlockedConsistencyMode(t *testing.T) {
	accepted := map[string]any{"accepted": true, "error_code": nil, "provider_destroy_calls": 1, "logical_server_state": "destroying"}
	tests := []struct {
		name    string
		fixture map[string]any
		want    map[string]any
	}{
		{"game-native current generation is refused",
			destroyBlockedFixture(true, "generation-002", map[string]any{"consistency_mode": "game_native"}),
			refusedDestroy("core.safety.backup_recovery_only")},
		{"online current generation is refused",
			destroyBlockedFixture(true, "generation-002", map[string]any{"consistency_mode": "online"}),
			refusedDestroy("core.safety.backup_recovery_only")},
		{"null consistency mode is refused",
			destroyBlockedFixture(true, "generation-002", map[string]any{"consistency_mode": nil}),
			refusedDestroy("core.safety.backup_recovery_only")},
		{"offline current generation is accepted",
			destroyBlockedFixture(true, "generation-002", map[string]any{"consistency_mode": "offline"}),
			accepted},
		{"undeclared mode current generation keeps the existing path",
			destroyBlockedFixture(true, "generation-002", nil),
			accepted},
		{"game-native stale generation reports the generation mismatch",
			destroyBlockedFixture(true, "generation-001", map[string]any{"consistency_mode": "game_native"}),
			refusedDestroy("core.safety.backup_generation_mismatch")},
		{"game-native unverified reports the unverified backup",
			destroyBlockedFixture(false, "generation-002", map[string]any{"consistency_mode": "game_native"}),
			refusedDestroy("core.safety.backup_not_verified")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := evaluateSafetyDestroyBlocked(test.fixture)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("evaluateSafetyDestroyBlocked = %#v, want %#v", got, test.want)
			}
		})
	}
}
