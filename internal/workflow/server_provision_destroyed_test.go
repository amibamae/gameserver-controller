package workflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// protocol/lifecycle.md allows destroyed -> provisioning ("authorized
// replacement/reprovision ... for the same logical server"), and section 5.7
// requires a replacement to restore a selected verified backup. These tests
// pin that server.provision starts only from an unprovisioned server or a
// destroyed one being replaced from a backup, with no attached instance, at
// planning, at the provider create and in the lifecycle projection.

const (
	provisionNotUnprovisioned  = "server.provision requires an unprovisioned logical server without an attached instance"
	provisionDestroyedNoBackup = "server.provision of a destroyed logical server requires a verified restore backup"
	provisionCreateRefused     = "provider create requires an unprovisioned logical server"
)

// provisionFromState returns a fixture whose stored server reads back in
// state, with an attached instance when attached is set. A restoring
// fixture's request names a verified backup.
func provisionFromState(t *testing.T, state protocolstate.ServerState, attached, restoring bool) (provisionPlanFixture, []store.OperationStep) {
	t.Helper()
	f := newProvisionPlanFixture(t)
	var steps []store.OperationStep
	if restoring {
		_, steps = provisionRestoreSetup(t, &f)
	}
	f.workflow.servers = provisionR3Servers{LifecycleOperationStore: f.workflow.servers, change: func(server *store.LogicalServer) {
		server.LifecycleState = state
		server.DesiredState = "destroyed"
		if attached {
			server.InstanceRef = json.RawMessage(provisionTestInstance)
		}
	}}
	return f, steps
}

func TestServerProvisionPlanStartsOnlyFromUnprovisionedOrReplacedDestroyed(t *testing.T) {
	cases := []struct {
		name      string
		state     protocolstate.ServerState
		attached  bool
		restoring bool
		want      string
	}{
		{"unprovisioned", protocolstate.ServerUnprovisioned, false, false, ""},
		{"unprovisioned with restore", protocolstate.ServerUnprovisioned, false, true, ""},
		{"destroyed replaced from a backup", protocolstate.ServerDestroyed, false, true, ""},
		{"destroyed without a backup", protocolstate.ServerDestroyed, false, false, provisionDestroyedNoBackup},
		{"destroyed with an attached instance", protocolstate.ServerDestroyed, true, true, provisionNotUnprovisioned},
		{"unprovisioned with an attached instance", protocolstate.ServerUnprovisioned, true, false, provisionNotUnprovisioned},
	}
	for _, state := range []protocolstate.ServerState{
		protocolstate.ServerProvisioning, protocolstate.ServerPreparing, protocolstate.ServerStarting,
		protocolstate.ServerValidating, protocolstate.ServerReady, protocolstate.ServerDegraded,
		protocolstate.ServerDraining, protocolstate.ServerStopping, protocolstate.ServerBackingUp,
		protocolstate.ServerStopped, protocolstate.ServerRestoring, protocolstate.ServerDestroying,
		protocolstate.ServerFailed,
	} {
		cases = append(cases, struct {
			name      string
			state     protocolstate.ServerState
			attached  bool
			restoring bool
			want      string
		}{string(state) + " with restore", state, false, true, provisionNotUnprovisioned})
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			f, _ := provisionFromState(t, test.state, test.attached, test.restoring)
			steps, err := f.workflow.BuildPlan(context.Background(), f.operation)
			if got := provisionErrText(err); got != test.want {
				t.Fatalf("BuildPlan error = %q, want %q", got, test.want)
			}
			if test.want == "" && test.restoring && steps[0].StepID != provisionCompatibilityStep {
				t.Fatalf("first planned step = %q, want the backup compatibility check before the provider create", steps[0].StepID)
			}
		})
	}
}

func TestServerProvisionCreateFromDestroyedRequiresCompatibleBackup(t *testing.T) {
	t.Run("without a backup", func(t *testing.T) {
		f, _ := provisionFromState(t, protocolstate.ServerDestroyed, false, false)
		steps, err := newProvisionPlanFixture(t).workflow.BuildPlan(context.Background(), f.operation)
		if err != nil {
			t.Fatal(err)
		}
		f.operation.Steps = steps
		create := steps[provisionStepIndex(f.operation, provisionCreateStep)]
		if got := provisionErrText(f.workflow.CheckPreconditions(context.Background(), f.operation, create)); got != provisionCreateRefused {
			t.Fatalf("create error = %q, want %q", got, provisionCreateRefused)
		}
	})
	t.Run("before the compatibility check", func(t *testing.T) {
		f, steps := provisionFromState(t, protocolstate.ServerDestroyed, false, true)
		f.operation.Steps = steps
		want := "provider create requires a complete compatible-backup result"
		if got := provisionErrText(f.workflow.CheckPreconditions(context.Background(), f.operation, steps[1])); got != want {
			t.Fatalf("create error = %q, want %q", got, want)
		}
	})
	t.Run("after the compatibility check", func(t *testing.T) {
		f, steps := provisionFromState(t, protocolstate.ServerDestroyed, false, true)
		steps[0].Status = protocolstate.StepSucceeded
		steps[0].Output = provisionCompatibleOutput(t, steps[0], time.Now().UTC())
		f.operation.Steps = steps
		if err := f.workflow.CheckPreconditions(context.Background(), f.operation, steps[1]); err != nil {
			t.Fatalf("create on a destroyed server after a compatible backup: %v", err)
		}
		steps[1].Attempt = 1
		if got := provisionErrText(f.workflow.CheckPreconditions(context.Background(), f.operation, steps[1])); got != provisionCreateRefused {
			t.Fatalf("retried create error = %q, want %q", got, provisionCreateRefused)
		}
	})
}

func TestServerProvisionProjectsDestroyedServerOnlyForReplacement(t *testing.T) {
	f, _ := provisionFromState(t, protocolstate.ServerDestroyed, false, true)
	stored, err := f.store.GetLogicalServer(provisionTestEnv, provisionTestServer)
	if err != nil {
		t.Fatal(err)
	}
	stored.Record.LifecycleState = protocolstate.ServerDestroyed
	stored.Record.DesiredState = "destroyed"
	plain := newProvisionPlanFixture(t).operation.RequestSnapshot.Parameters
	cases := []struct {
		name       string
		status     protocolstate.OperationStatus
		parameters json.RawMessage
		wantState  protocolstate.ServerState
		wantChange bool
		wantErr    string
	}{
		{"accepted replacement waits", protocolstate.OperationPending, f.operation.RequestSnapshot.Parameters, protocolstate.ServerDestroyed, false, ""},
		{"running replacement provisions", protocolstate.OperationRunning, f.operation.RequestSnapshot.Parameters, protocolstate.ServerProvisioning, true, ""},
		{"running without a backup", protocolstate.OperationRunning, plain, "", false, provisionDestroyedNoBackup},
		{"undecodable request", protocolstate.OperationRunning, json.RawMessage(`[`), "", false, "persisted provision request cannot be decoded"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			operation := f.operation
			operation.Status = test.status
			operation.RequestSnapshot.Parameters = test.parameters
			next, changed, err := f.workflow.ProjectLifecycle(operation, stored)
			if got := provisionErrText(err); got != test.wantErr {
				t.Fatalf("projection error = %q, want %q", got, test.wantErr)
			}
			if next.LifecycleState != test.wantState || changed != test.wantChange {
				t.Fatalf("projection = %q changed %t, want %q changed %t", next.LifecycleState, changed, test.wantState, test.wantChange)
			}
		})
	}
}
