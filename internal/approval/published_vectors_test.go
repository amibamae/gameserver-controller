package approval

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

const vectorDestroyAction = "hosting.instance.destroy"

// vectorBinding is the plan identity in a published approval vector, for
// both the destroy request and the approval.
type vectorBinding struct {
	Action          string          `json:"action"`
	ServerID        string          `json:"logical_server_id"`
	EnvironmentID   string          `json:"environment_id"`
	InstanceRef     json.RawMessage `json:"instance_ref"`
	PlanFingerprint string          `json:"plan_fingerprint"`
}

type approvalVector struct {
	EvaluationTime time.Time     `json:"evaluation_time"`
	Request        vectorBinding `json:"request_binding"`
	Preconditions  struct {
		Approval struct {
			vectorBinding
			Approver  string    `json:"approver_id"`
			ExpiresAt time.Time `json:"expires_at"`
		} `json:"approval"`
	} `json:"core_preconditions"`
	Expected struct {
		Bound bool `json:"approval_bound"`
	} `json:"expected"`
}

// TestPublishedDestroyApprovalCases translates the published
// hosting.instance.destroy approval vectors into server.destroy plans. The
// vectors use a synthetic plan fingerprint; the manager computes its own over
// the backup as well, so the vector's fingerprint stands in for the backup
// ID. A plan that differs in the vector then differs here.
func TestPublishedDestroyApprovalCases(t *testing.T) {
	want := map[string]error{
		"exact-scope": nil, "environment-mismatch": ErrPlanMismatch, "plan-mismatch": ErrPlanMismatch,
		"target-mismatch": ErrPlanMismatch, "wrong-action": ErrPlanMismatch, "expired": store.ErrApprovalExpired,
		"missing-approver": store.ErrApprovalInvalid,
	}
	pattern := filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "hosting-instance-destroy-approval-*.json")
	paths, err := filepath.Glob(pattern)
	if err != nil || len(paths) != len(want) {
		t.Fatalf("published approval vectors = %d, %v, want %d", len(paths), err, len(want))
	}
	for name, wantErr := range want {
		t.Run(name, func(t *testing.T) {
			vector := loadApprovalVector(t, name)
			f := newFixture(t)
			err := vector.check(t, f)
			if !errors.Is(err, wantErr) || (err == nil) != vector.Expected.Bound {
				t.Fatalf("approval = %v, want %v; the vector says bound %v", err, wantErr, vector.Expected.Bound)
			}
		})
	}
}

func loadApprovalVector(t *testing.T, name string) approvalVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "hosting-instance-destroy-approval-"+name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector approvalVector
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	if vector.Request.Action != vectorDestroyAction {
		t.Fatalf("vector requests %q, want %s", vector.Request.Action, vectorDestroyAction)
	}
	return vector
}

// check grants the vector's approval and uses it for the vector's request at
// the evaluation time, first while planning and then at dispatch, which must
// agree. It returns the refusal, and confirms that only an accepted approval
// is bound to the operation.
func (v approvalVector) check(t *testing.T, f fixture) error {
	t.Helper()
	approved := v.Preconditions.Approval
	*f.now = v.EvaluationTime.Add(-time.Hour)
	granted, err := f.manager.Grant(Grant{Plan: approved.plan(), Approver: approved.Approver, Lifetime: approved.ExpiresAt.Sub(*f.now)})
	if err != nil {
		return err
	}
	*f.now = v.EvaluationTime
	request := v.Request.plan()
	server := store.LogicalServer{ServerID: request.ServerID, EnvironmentID: request.EnvironmentID, InstanceRef: request.InstanceRef,
		DataGenerationID: request.DataGenerationID, DataGenerationStatus: "known"}
	backup := workflow.VerifiedServerBackup{BackupID: request.BackupID, StorageProfile: request.BackupProfile}
	planned := f.destroy(granted.ID, planning("vector-destroy"), server, backup)
	err = f.destroy(granted.ID, dispatching("vector-destroy"), server, backup)
	if !errors.Is(planned, err) {
		t.Fatalf("planning check = %v, dispatch check = %v, want the same answer", planned, err)
	}
	if bound := f.bound(t, granted.ID); (bound == "vector-destroy") != (err == nil) {
		t.Fatalf("approval is bound to %q after %v", bound, err)
	}
	return err
}

// plan is the server operation for a vector binding. The vectors' other
// action is not destructive and cannot be approved at all, so an approval for
// it becomes one for the other operation that can be: server.restore. That
// also drops the backup profile, which a restore never has, so this vector
// does not isolate the action; the test below does.
func (b vectorBinding) plan() Plan {
	plan := Plan{Action: actionDestroy, ServerID: b.ServerID, EnvironmentID: b.EnvironmentID, InstanceRef: b.InstanceRef,
		BackupID: b.PlanFingerprint, BackupProfile: "vector-profile", DataGenerationID: "vector-generation"}
	if b.Action != vectorDestroyAction {
		plan.Action, plan.BackupProfile = actionRestore, ""
	}
	return plan
}

// TestDestroyRefusesAnApprovalThatDiffersOnlyInItsAction stores a restore
// approval whose fingerprint is that of the destroy plan. Grant cannot create
// one; the stored action alone must still refuse the destroy.
func TestDestroyRefusesAnApprovalThatDiffersOnlyInItsAction(t *testing.T) {
	f := newFixture(t)
	record, err := f.store.GetDestructiveApproval(f.grant(t, destroyPlan()))
	if err != nil {
		t.Fatal(err)
	}
	record.ID, record.Action = strings.Repeat("ab", 16), actionRestore
	if err := f.store.CreateDestructiveApproval(record); err != nil {
		t.Fatal(err)
	}
	if err := f.destroy(record.ID, dispatching("op-1"), testServer(), testBackup()); !errors.Is(err, ErrPlanMismatch) {
		t.Fatalf("destroy with a restore approval = %v, want %v", err, ErrPlanMismatch)
	}
	if got := f.bound(t, record.ID); got != "" {
		t.Fatalf("refused approval is bound to %q", got)
	}
}
