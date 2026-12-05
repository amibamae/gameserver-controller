package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/inputbinding"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

var recoverPlanRule = newRuntimePlanRule("recover", protocolstate.ServerReady)

// BuildPlan pins the exact instance, adapters, unit, release, readiness
// check set and capability versions before acceptance. It refuses a server
// without a recovery profile and a server whose recovery budget is spent.
func (w *ServerRecoverWorkflow) BuildPlan(ctx context.Context, operation store.OperationRecord) ([]store.OperationStep, error) {
	if err := checkPlanRequest(ctx, w.planSchemas(), operation, recoverPlanRule); err != nil {
		return nil, err
	}
	expected, err := decodeRecoverParameters(operation.RequestSnapshot.Parameters)
	if err != nil {
		return nil, err
	}
	server, err := loadRecoverableServer(w.servers, operation, expected)
	if err != nil {
		return nil, err
	}
	profile, err := resolveTrustedProfile(ctx, server, w.profiles.ResolveServerRecover, validateRecoverProfile, "recover")
	if err != nil {
		return nil, err
	}
	if err := w.checkBudget(operation, profile.Budget); err != nil {
		return nil, err
	}
	return w.encodeRecoverPlan(recoverPlan{operation: operation, server: server, profile: profile, expiresAt: w.clock().Add(w.ttl)})
}

func decodeRecoverParameters(raw json.RawMessage) (json.RawMessage, error) {
	var parameters serverRecoverParameters
	if err := json.Unmarshal(raw, &parameters); err != nil {
		return nil, errors.New("decode server.recover parameters")
	}
	if !isObject(parameters.ExpectedInstance) {
		return nil, errors.New("server.recover requires expected_instance_ref naming the current managed instance")
	}
	return parameters.ExpectedInstance, nil
}

// loadRecoverableServer loads the target, requires a ready or degraded
// server with a managed instance and binds the expected instance to it.
func loadRecoverableServer(servers store.LifecycleOperationStore, operation store.OperationRecord, expected json.RawMessage) (store.LogicalServer, error) {
	stored, err := servers.GetLogicalServer(operation.Target.EnvironmentID, operation.Target.ServerID)
	if err != nil {
		return store.LogicalServer{}, fmt.Errorf("load logical server for recover plan: %w", err)
	}
	server := stored.Record
	if !recoverableState(server.LifecycleState) || len(server.InstanceRef) == 0 {
		return store.LogicalServer{}, errors.New("server.recover requires a ready or degraded logical server with a managed instance")
	}
	if err := bindPlannedInstance(operation.Target.InstanceRef, expected, server.InstanceRef); err != nil {
		return store.LogicalServer{}, err
	}
	return server, nil
}

func recoverableState(state protocolstate.ServerState) bool {
	return state == protocolstate.ServerReady || state == protocolstate.ServerDegraded
}

// checkBudget refuses a plan when the server's persisted recovery attempts
// leave no attempt for this operation now.
func (w *ServerRecoverWorkflow) checkBudget(operation store.OperationRecord, policy store.RecoveryBudgetPolicy) error {
	attempts, err := w.budget.RecoveryAttempts(operation.Target.EnvironmentID, operation.Target.ServerID)
	if err != nil {
		return fmt.Errorf("load recovery attempts: %w", err)
	}
	if err := store.CheckRecoveryBudget(attempts, policy, operation.OperationID, w.clock()); err != nil {
		return fmt.Errorf("server.recover refused: %w", err)
	}
	return nil
}

// recoverPlan is what the plan rows are built from. expiresAt bounds the
// readiness assertion sent with the re-registration.
type recoverPlan struct {
	operation store.OperationRecord
	server    store.LogicalServer
	profile   ServerRecoverProfile
	expiresAt time.Time
}

func (w *ServerRecoverWorkflow) encodeRecoverPlan(plan recoverPlan) ([]store.OperationStep, error) {
	rows := recoverPlanRows(plan)
	capabilities, err := resolvePlannedCapabilities(w.adapters, w.schemas.ProtocolVersion(), rows)
	if err != nil {
		return nil, err
	}
	if err := w.verifyRecoverReadiness(plan); err != nil {
		return nil, err
	}
	steps, err := encodePlannedSteps(w.schemas, rows, capabilities)
	if err != nil {
		return nil, err
	}
	if err := checkRecoverRuntimeIdentity(steps); err != nil {
		return nil, err
	}
	return steps, nil
}

func (w *ServerRecoverWorkflow) verifyRecoverReadiness(plan recoverPlan) error {
	descriptor, err := w.adapters.Descriptor(plan.profile.GameAdapterID)
	if err != nil {
		return fmt.Errorf("resolve game adapter %q: %w", plan.profile.GameAdapterID, err)
	}
	return verifyReadinessSetDeclared(descriptor, plan.server.EnvironmentID, plan.profile.startProfile())
}

// recoverRuntimeIdentitySteps must pin the capability versions that report
// runtime_id, so readiness can be bound to the new runtime.
var recoverRuntimeIdentitySteps = []runtimeIdentityStep{
	{stepID: recoverInspectRuntimeStep, capability: "execution.unit.inspect"},
	{stepID: recoverVerifyRuntimeStep, capability: "execution.unit.inspect"},
	{stepID: recoverReadinessStep, capability: "game.readiness.check"},
}

func checkRecoverRuntimeIdentity(steps []store.OperationStep) error {
	return checkRuntimeIdentityVersions(steps, recoverRuntimeIdentitySteps, "server.recover")
}

// recoverPlanRows is the server.recover plan. The restart input binds the
// expected runtime and the save confirmation from this operation's own
// steps; the registration binds the readiness observation time.
func recoverPlanRows(plan recoverPlan) []plannedRuntimeStep {
	server, profile := plan.server, plan.profile
	gameTarget := recoverGameTarget(server)
	rows := []plannedRuntimeStep{
		{id: recoverInspectInstanceStep, adapterID: adapterIDFromRef(server.InstanceRef), category: adapter.CategoryHosting,
			capability: "hosting.instance.inspect", schemaStem: "hosting:instance-inspect",
			input: map[string]any{"instance_ref": server.InstanceRef}},
		{id: recoverHealthStep, adapterID: profile.GameAdapterID, category: adapter.CategoryGame,
			capability: "game.health.check", schemaStem: "game:health-check",
			input: map[string]any{
				"server_id": server.ServerID, "environment_id": server.EnvironmentID, "instance_ref": server.InstanceRef,
				"game_release_id": profile.GameReleaseID, "required_check_ids": profile.HealthCheckIDs,
			}},
		recoverUnitInspectRow(recoverInspectRuntimeStep, profile),
		{id: recoverDrainStep, adapterID: profile.ProxyAdapterID, category: adapter.CategoryIntegration,
			capability: "integration.proxy.backend.drain", schemaStem: "integrations:proxy-backend-drain", mutating: true,
			input: map[string]any{"target": recoverProxyTarget(server, profile)}},
		{id: recoverSaveStep, adapterID: profile.GameAdapterID, category: adapter.CategoryGame,
			capability: "game.save.request", schemaStem: "game:save-request", mutating: true,
			input: map[string]any{"target": gameTarget, "release_id": profile.GameReleaseID, "reason": "operator_request"}},
		recoverRestartRow(server, profile),
		recoverUnitInspectRow(recoverVerifyRuntimeStep, profile),
		{id: recoverReadinessStep, adapterID: profile.GameAdapterID, category: adapter.CategoryGame,
			capability: "game.readiness.check", schemaStem: "game:readiness-check",
			input: map[string]any{
				"server_id": server.ServerID, "environment_id": server.EnvironmentID,
				"instance_ref": server.InstanceRef, "game_release_id": profile.GameReleaseID,
				"readiness_check_set_id": profile.ReadinessCheckSetID, "required_checks": profile.RequiredChecks,
			}},
		recoverRegisterRow(plan),
	}
	return rows
}

func recoverUnitInspectRow(id string, profile ServerRecoverProfile) plannedRuntimeStep {
	return plannedRuntimeStep{id: id, adapterID: profile.ExecutionAdapterID, category: adapter.CategoryExecution,
		capability: "execution.unit.inspect", schemaStem: "execution:systemd-unit-inspect",
		input: map[string]any{"unit_ref": profile.UnitRef}}
}

// recoverRestartRow restarts the exact inspected unit gracefully, never by
// force, with the runtime and save evidence recorded earlier in this plan.
func recoverRestartRow(server store.LogicalServer, profile ServerRecoverProfile) plannedRuntimeStep {
	return plannedRuntimeStep{id: recoverRestartStep, adapterID: profile.ExecutionAdapterID, category: adapter.CategoryExecution,
		capability: "execution.unit.restart", schemaStem: "execution:systemd-unit-restart", mutating: true,
		input: map[string]any{
			"unit_ref": profile.UnitRef, "target": recoverGameTarget(server), "release_id": profile.GameReleaseID,
			"grace_period_seconds": profile.GracePeriodSeconds, "force": false, "save_step_id": recoverSaveStep,
		},
		binding: []inputbinding.Binding{
			{TargetPointer: "/expected_runtime_id", SourceStepID: recoverInspectRuntimeStep, SourcePointer: "/runtime_id"},
			{TargetPointer: "/save_confirmation", SourceStepID: recoverSaveStep, SourcePointer: ""},
		}}
}

// recoverRegisterRow re-registers the backend with a readiness assertion
// for the exact instance and check set. Its observation time is bound from
// the readiness step; its expiry is fixed at planning, so the assertion is
// never valid longer than the assertion TTL after the readiness evaluation.
func recoverRegisterRow(plan recoverPlan) plannedRuntimeStep {
	server, profile := plan.server, plan.profile
	assertion := map[string]any{
		"assertion_id": recoverAssertionID(plan.operation), "server_id": server.ServerID,
		"environment_id": server.EnvironmentID, "instance_ref": server.InstanceRef,
		"readiness_check_set_id": profile.ReadinessCheckSetID,
		"expires_at":             plan.expiresAt.UTC().Format(time.RFC3339Nano),
	}
	return plannedRuntimeStep{id: recoverRegisterStep, adapterID: profile.ProxyAdapterID, category: adapter.CategoryIntegration,
		capability: "integration.proxy.backend.register", schemaStem: "integrations:proxy-backend-register", mutating: true,
		input: map[string]any{"target": recoverProxyTarget(server, profile), "readiness_assertion": assertion},
		binding: []inputbinding.Binding{
			{TargetPointer: "/readiness_assertion/observed_at", SourceStepID: recoverReadinessStep, SourcePointer: "/observed_at"},
		}}
}

func recoverGameTarget(server store.LogicalServer) map[string]any {
	return map[string]any{"server_id": server.ServerID, "environment_id": server.EnvironmentID, "instance_ref": server.InstanceRef}
}

func recoverProxyTarget(server store.LogicalServer, profile ServerRecoverProfile) map[string]any {
	return map[string]any{
		"server_id": server.ServerID, "environment_id": server.EnvironmentID,
		"backend_id": profile.BackendID, "instance_ref": server.InstanceRef,
	}
}

// recoverAssertionID derives the controller's readiness assertion ID from
// the operation, so a replayed plan names the same assertion.
func recoverAssertionID(operation store.OperationRecord) string {
	digest := sha256.Sum256([]byte("server.recover\x00" + operation.OperationID + "\x00" + operation.RequestFingerprint))
	return "readiness-recover-" + hex.EncodeToString(digest[:16])
}
