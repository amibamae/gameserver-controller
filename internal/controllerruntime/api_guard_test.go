package controllerruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/authkey"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

// These guards repeat checks that Runtime.Accept has already made, so its
// flow never reaches their refusals. They are called directly here so each
// fail-closed branch keeps a test if the earlier check moves.

func guardRecord(operationType string) store.OperationRecord {
	return store.OperationRecord{OperationType: operationType,
		Target: store.OperationTarget{ServerID: "server-a", EnvironmentID: "staging"}}
}

func guardAuthorizer(runtime *Runtime, operationType string) scopeAuthorizer {
	scope := authkey.Scope{Permission: PermissionFor(operationType), Environment: "staging", Resource: "server-a"}
	return scopeAuthorizer{principal: authkey.Principal{ActorID: "operator", Scopes: []authkey.Scope{scope}}, runtime: runtime}
}

func TestRuntimeGuardsRefuseUnavailableOperations(t *testing.T) {
	runtime := &Runtime{definitions: workflow.NewDefinitions()}
	ctx := context.Background()
	define := guardRecord("server.define")
	provision := guardRecord("server.provision")
	steps, err := runtime.plan(ctx, define)
	if steps != nil || !errors.Is(err, ErrUnsupportedOperation) {
		t.Fatalf("plan(unregistered server.define) = %v, %v; want %v", steps, err, ErrUnsupportedOperation)
	}
	cases := []struct {
		name string
		call func() error
		want error
	}{
		{"AuthorizeOperation other actor", func() error {
			return guardAuthorizer(runtime, "server.provision").AuthorizeOperation(ctx, "someone-else", provision)
		}, ErrNotAuthorized},
		{"AuthorizeOperation scope for another operation", func() error {
			return guardAuthorizer(runtime, "server.start").AuthorizeOperation(ctx, "operator", provision)
		}, ErrNotAuthorized},
		{"AuthorizeOperation without a runnable workflow", func() error {
			return guardAuthorizer(runtime, "server.provision").AuthorizeOperation(ctx, "operator", provision)
		}, ErrUnsupportedOperation},
		{"AuthorizeReplay other actor", func() error {
			return guardAuthorizer(runtime, "server.define").AuthorizeReplay(ctx, "someone-else", define)
		}, ErrNotAuthorized},
		{"AuthorizeReplay without a runnable workflow", func() error {
			return guardAuthorizer(runtime, "server.define").AuthorizeReplay(ctx, "operator", define)
		}, ErrUnsupportedOperation},
	}
	for _, tc := range cases {
		if err := tc.call(); err != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, err, tc.want)
		}
	}
}
