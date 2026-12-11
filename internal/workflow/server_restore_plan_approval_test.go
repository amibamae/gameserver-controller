package workflow

import (
	"context"
	"errors"
	"testing"
)

// TestServerRestorePlanningChecksTheExactApproval pins that an overwrite
// restore checks its approval while the plan is built, like server.destroy,
// so a mismatched approval is refused before any step exists. A restore that
// does not replace data never consults the authorizer.
func TestServerRestorePlanningChecksTheExactApproval(t *testing.T) {
	refused := newRestoreR3Fixture(t, restoreR3Replace)
	refused.authorizer.err = errors.New("approval does not match the exact plan")
	steps, err := refused.workflow.BuildPlan(context.Background(), refused.operation)
	if err == nil || err.Error() != "authorize exact server.restore request: approval does not match the exact plan" {
		t.Fatalf("BuildPlan = %d steps, %v; want the exact authorization refusal", len(steps), err)
	}
	if steps != nil || refused.authorizer.calls != 1 {
		t.Fatalf("refused plan returned %d steps after %d authorizer calls, want none after 1", len(steps), refused.authorizer.calls)
	}

	keep := newRestoreR3Fixture(t, `{"backup_id":"backup-1"}`)
	keep.authorizer.err = errors.New("must not be consulted")
	_, err = keep.workflow.BuildPlan(context.Background(), keep.operation)
	if keep.authorizer.calls != 0 {
		t.Fatalf("restore without replace_existing_data checked authorization %d times (err %v)", keep.authorizer.calls, err)
	}
}
