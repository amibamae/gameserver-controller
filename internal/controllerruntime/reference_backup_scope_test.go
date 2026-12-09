package controllerruntime

import (
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestBackupAuthorizationRequiresExactStorageWriteScope(t *testing.T) {
	const actor = "test-operator"
	target := store.OperationTarget{EnvironmentID: "staging", ServerID: "paper-test"}
	record := store.OperationRecord{OperationType: "server.backup", Target: target}
	cases := []struct {
		name       string
		permission authkey.Scope
		want       error
	}{
		{name: "operation scope only", want: ErrNotAuthorized},
		{name: "read permission", permission: authkey.Scope{Permission: "storage.backup.read", Environment: "staging", Resource: "paper-test"}, want: ErrNotAuthorized},
		{name: "different environment", permission: authkey.Scope{Permission: "storage.backup.write", Environment: "production", Resource: "paper-test"}, want: ErrNotAuthorized},
		{name: "different server", permission: authkey.Scope{Permission: "storage.backup.write", Environment: "staging", Resource: "other-server"}, want: ErrNotAuthorized},
		{name: "exact write", permission: authkey.Scope{Permission: "storage.backup.write", Environment: "staging", Resource: "paper-test"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scopes := []authkey.Scope{{Permission: "server.backup", Environment: target.EnvironmentID, Resource: target.ServerID}, tc.permission}
			policy := scopeAuthorizer{principal: authkey.Principal{ActorID: actor, Scopes: scopes}}
			if err := policy.AuthorizeTarget(t.Context(), actor, record); !errors.Is(err, tc.want) {
				t.Fatalf("target authorization = %v, want %v", err, tc.want)
			}
			if tc.want != nil {
				if err := policy.AuthorizeReplay(t.Context(), actor, record); !errors.Is(err, tc.want) {
					t.Fatalf("replay authorization = %v, want %v", err, tc.want)
				}
			}
		})
	}
}
