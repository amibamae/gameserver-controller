package workflow

import (
	"context"
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Requirement (protocol/conformance/requirements.md, Operations): successful
// results bind to the durable target, and readiness in a result names that
// target and is current at completion. Vectors:
// typed-provision-backup-restore-*.json and
// typed-restore-data-generation-not-rotated.json.
//
// The published provision, backup, restore and destroy operations run through
// the checks that gate their lifecycle projections, at the vector's completion
// time.

const publishedRestoredGeneration = "generation-test-003"

type publishedLifecycleVector struct {
	Input struct {
		Provision store.OperationRecord `json:"provision_operation"`
		Backup    store.OperationRecord `json:"backup_operation"`
		Restore   store.OperationRecord `json:"restore_operation"`
		Destroy   store.OperationRecord `json:"destroy_operation"`
	} `json:"input"`
	Expected map[string]bool `json:"expected"`
}

// loadPublishedLifecycleVector loads a vector and replaces the names that the
// protocol leaves to the controller with the ones this controller assigns: a
// backup is named after its operation, its manifest has this controller's
// version, and a restore derives the new data generation from its operation.
// A generation the vector did not rotate is left as published.
func loadPublishedLifecycleVector(t *testing.T, name string) publishedLifecycleVector {
	t.Helper()
	var vector publishedLifecycleVector
	loadPublishedResultVector(t, name, &vector)
	nameBackupAsController(t, &vector.Input.Backup)
	nameRestoreAsController(t, &vector.Input.Restore)
	return vector
}

// nameBackupAsController gives a published backup this controller's backup ID
// and manifest version, and the stopped-runtime step its result check reads.
func nameBackupAsController(t *testing.T, backup *store.OperationRecord) {
	t.Helper()
	backup.Result = startStopR3EditResult(t, backup.Result, func(_, data map[string]any) {
		manifest := data["manifest"].(map[string]any)
		data["backup_id"], manifest["backup_id"] = backup.OperationID, backup.OperationID
		manifest["manifest_version"] = backupManifestVersion
	})
	backup.Steps = []store.OperationStep{{
		StepID: backupVerifyStoppedStep, Status: protocolstate.StepSucceeded, Attempt: 1,
		Input:  json.RawMessage(`{"unit_ref":` + backupStoppedUnit + `}`),
		Output: json.RawMessage(`{"unit_ref":` + backupStoppedUnit + `,"state":"stopped","observed_at":"2026-11-06T07:11:00Z"}`),
	}}
}

// nameRestoreAsController gives a published restore the data generation this
// controller derives, unless the vector did not rotate it.
func nameRestoreAsController(t *testing.T, restore *store.OperationRecord) {
	t.Helper()
	restore.Result = startStopR3EditResult(t, restore.Result, func(_, data map[string]any) {
		if data["data_generation_id"] == publishedRestoredGeneration {
			data["data_generation_id"] = restoreDataGeneration(restore.OperationID)
		}
	})
}

// publishedResultServer is the stored server an operation of the vector acts
// on: its target, holding the generation the published backup captured.
func publishedResultServer(operation store.OperationRecord) store.LogicalServer {
	return store.LogicalServer{ServerID: operation.Target.ServerID, EnvironmentID: operation.Target.EnvironmentID,
		InstanceRef: operation.Target.InstanceRef, DataGenerationID: "generation-test-002"}
}

func publishedBackupState(t *testing.T, operation store.OperationRecord) protocolstate.ServerState {
	t.Helper()
	var result struct {
		Data backupResultData `json:"operation_data"`
	}
	if err := json.Unmarshal(operation.Result, &result); err != nil {
		t.Fatal(err)
	}
	return protocolstate.ServerState(result.Data.FinalState)
}

func TestPublishedLifecycleResultVectors(t *testing.T) {
	schemas := workflowTestSchemas(t)
	for _, name := range []string{
		"typed-provision-backup-restore-destroy-results.json",
		"typed-provision-backup-restore-destroy-target-mismatch.json",
		"typed-provision-backup-restore-readiness-binding.json",
		"typed-provision-backup-restore-readiness-freshness.json",
		"typed-restore-data-generation-not-rotated.json",
	} {
		t.Run(name, func(t *testing.T) {
			vector := loadPublishedLifecycleVector(t, name)
			provision, backup, restore, destroy := vector.Input.Provision, vector.Input.Backup, vector.Input.Restore, vector.Input.Destroy
			accepted := map[string]bool{
				// The provision target names no instance; the backup's names the one it created.
				"provision_result_bound": hasValidProvisionResult(provision.Result, provision.Target, backup.Target.InstanceRef, schemas, *provision.CompletedAt),
				"backup_result_bound":    hasValidBackupResult(backup, publishedResultServer(backup), schemas, publishedBackupState(t, backup), *backup.CompletedAt),
				"restore_result_bound":   hasValidRestoreResult(restore, publishedResultServer(restore), schemas, *restore.CompletedAt),
				"destroy_result_bound":   hasValidServerDestroyResult(destroy, publishedResultServer(destroy), schemas),
			}
			for check, got := range accepted {
				want, published := vector.Expected[check]
				if !published || got != want {
					t.Errorf("%s = %v; want %v (published: %v)", check, got, want, published)
				}
			}
		})
	}
}

// readinessEdit is one change to the readiness assertion in a valid result.
type readinessEdit struct {
	name, field string
	value       any
	accepted    bool
}

func readinessEdits(completedAt time.Time) []readinessEdit {
	at := func(offset time.Duration) string { return completedAt.Add(offset).Format(time.RFC3339Nano) }
	return []readinessEdit{
		{name: "observed at completion", field: "observed_at", value: at(0), accepted: true},
		{name: "observed after completion", field: "observed_at", value: at(time.Nanosecond)},
		{name: "expires after completion", field: "expires_at", value: at(time.Nanosecond), accepted: true},
		{name: "expires at completion", field: "expires_at", value: at(0)},
		{name: "another server", field: "server_id", value: "other-server"},
		{name: "another environment", field: "environment_id", value: "other"},
		{name: "another instance", field: "instance_ref", value: map[string]any{"adapter_id": "hosting.example", "environment_id": "test",
			"resource_kind": "instance", "external_id": "instance-other"}},
		{name: "not in the schema", field: "unexpected", value: true},
	}
}

// TestLifecycleResultsRequireExactCurrentReadiness changes one field of the
// readiness assertion at a time in results that are otherwise accepted.
func TestLifecycleResultsRequireExactCurrentReadiness(t *testing.T) {
	schemas := workflowTestSchemas(t)
	vector := loadPublishedLifecycleVector(t, "typed-provision-backup-restore-readiness-freshness.json")
	provision, backup, restore := vector.Input.Provision, vector.Input.Backup, vector.Input.Restore
	checks := []struct {
		operation store.OperationRecord
		accepts   func(store.OperationRecord) bool
	}{
		{provision, func(o store.OperationRecord) bool {
			return hasValidProvisionResult(o.Result, o.Target, backup.Target.InstanceRef, schemas, *o.CompletedAt)
		}},
		{backup, func(o store.OperationRecord) bool {
			return hasValidBackupResult(o, publishedResultServer(o), schemas, protocolstate.ServerReady, *o.CompletedAt)
		}},
		{restore, func(o store.OperationRecord) bool {
			return hasValidRestoreResult(o, publishedResultServer(o), schemas, *o.CompletedAt)
		}},
	}
	for _, check := range checks {
		for _, edit := range readinessEdits(*check.operation.CompletedAt) {
			t.Run(check.operation.OperationType+"/"+edit.name, func(t *testing.T) {
				changed := check.operation
				changed.Result = startStopR3EditResult(t, changed.Result, func(_, data map[string]any) {
					assertion := data["readiness_assertion"].(map[string]any)
					assertion["observed_at"] = changed.CompletedAt.Add(-time.Second).Format(time.RFC3339Nano)
					assertion["expires_at"] = changed.CompletedAt.Add(time.Second).Format(time.RFC3339Nano)
					assertion[edit.field] = edit.value
				})
				if got := check.accepts(changed); got != edit.accepted {
					t.Fatalf("result accepted = %v; want %v", got, edit.accepted)
				}
			})
		}
	}
}

// TestResultReadinessMustMatchItsSchema pins the check that server.start relies
// on: its result check does not validate the whole result against a schema.
func TestResultReadinessMustMatchItsSchema(t *testing.T) {
	now := time.Now().UTC()
	server := backupLifecycleServer(protocolstate.ServerValidating)
	valid := map[string]any{"assertion_id": "readiness-1", "server_id": server.ServerID, "environment_id": server.EnvironmentID,
		"instance_ref": server.InstanceRef, "readiness_check_set_id": "paper.checks",
		"observed_at": now.Add(-time.Second).Format(time.RFC3339Nano), "expires_at": now.Add(time.Minute).Format(time.RFC3339Nano)}
	without := maps.Clone(valid)
	delete(without, "assertion_id")
	extra := maps.Clone(valid)
	extra["unexpected"] = true
	for name, test := range map[string]struct {
		assertion any
		want      bool
	}{
		"valid":                {assertion: valid, want: true},
		"without assertion_id": {assertion: without},
		"with another field":   {assertion: extra},
		"not an object":        {assertion: "ready"},
	} {
		t.Run(name, func(t *testing.T) {
			raw := restoreR3JSON(t, test.assertion)
			if got := resultReadinessBound(raw, serverReadinessSubject(server), workflowTestSchemas(t), now); got != test.want {
				t.Fatalf("resultReadinessBound = %v; want %v", got, test.want)
			}
		})
	}
}

// readyProjection is a validating server whose operation succeeded with a
// result that makes it ready, and the error its projection gives otherwise.
type readyProjection struct {
	projector LifecycleProjector
	operation store.OperationRecord
	server    store.StoredLogicalServer
	refusal   string
}

func provisionReadyProjection(t *testing.T) readyProjection {
	t.Helper()
	c := provisionR3Complete(t, false)
	result, err := c.f.workflow.BuildSuccessResult(context.Background(), c.operation)
	if err != nil {
		t.Fatal(err)
	}
	server, err := c.f.workflow.servers.GetLogicalServer(provisionTestEnv, provisionTestServer)
	if err != nil {
		t.Fatal(err)
	}
	c.operation.Result = result
	return readyProjection{projector: c.f.workflow, operation: c.operation, server: server,
		refusal: "terminal server.provision result lacks exact instance and readiness evidence"}
}

func backupReadyProjection(t *testing.T) readyProjection {
	t.Helper()
	server := backupLifecycleServer(protocolstate.ServerValidating)
	operation := store.OperationRecord{OperationID: "backup-1", OperationType: "server.backup",
		Target: store.OperationTarget{ServerID: server.ServerID, EnvironmentID: server.EnvironmentID}}
	operation.Result = backupReadyResult(operation, server)
	return readyProjection{projector: &ServerBackupWorkflow{schemas: acceptAllTestSchemas{version: "1.0.0"}}, operation: operation,
		server:  store.StoredLogicalServer{Record: server},
		refusal: "terminal server.backup result lacks exact ready-state manifest and readiness evidence"}
}

func restoreReadyProjection(t *testing.T) readyProjection {
	t.Helper()
	fixture := newPlannedRestoreR3Fixture(t, restoreR3ReplaceStart)
	restoreR3CompleteAll(t, fixture)
	assertion, err := BuildReadinessAssertion(fixture.workflow.schemas, fixture.operation, *fixture.server(), restoreReadinessStep, fixture.workflow.assertionTTL)
	if err != nil {
		t.Fatal(err)
	}
	result := restoreR3Patch(t, restoreR3RestoreResultBase(t, fixture), "ready", "operation_data", "final_lifecycle_state")
	fixture.operation.Result = restoreR3Patch(t, result, assertion, "operation_data", "readiness_assertion")
	fixture.servers.record.Record.LifecycleState = protocolstate.ServerValidating
	return readyProjection{projector: fixture.workflow, operation: fixture.operation, server: fixture.servers.record,
		refusal: "terminal server.restore result does not match exact target and data generation"}
}

// TestReadyProjectionsRefuseUnboundReadiness pins that the running
// projections, which read the current time, apply the check: a result with an
// expired or foreign readiness assertion changes nothing.
func TestReadyProjectionsRefuseUnboundReadiness(t *testing.T) {
	expired := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
	for name, build := range map[string]func(*testing.T) readyProjection{
		"provision": provisionReadyProjection, "backup": backupReadyProjection, "restore": restoreReadyProjection,
	} {
		for _, edit := range []readinessEdit{
			{name: "unchanged", accepted: true},
			{name: "expired", field: "expires_at", value: expired},
			{name: "another server", field: "server_id", value: "other-server"},
		} {
			t.Run(name+"/"+edit.name, func(t *testing.T) {
				p := build(t)
				p.operation.Status = protocolstate.OperationSucceeded
				if edit.field != "" {
					p.operation.Result = restoreR3Patch(t, p.operation.Result, edit.value, "operation_data", "readiness_assertion", edit.field)
				}
				next, changed, err := p.projector.ProjectLifecycle(p.operation, p.server)
				if edit.accepted {
					if err != nil || !changed || next.LifecycleState != protocolstate.ServerReady {
						t.Fatalf("projection = %s changed=%v error=%v; want ready", next.LifecycleState, changed, err)
					}
					return
				}
				if changed || restoreR3ErrText(err) != p.refusal {
					t.Fatalf("projection changed=%v error=%q; want no change and %q", changed, restoreR3ErrText(err), p.refusal)
				}
			})
		}
	}
}
