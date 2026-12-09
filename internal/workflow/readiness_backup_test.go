package workflow

import (
	"testing"
	"time"
)

// TestBuildReadinessAssertionAcceptsAResumedBackup covers the resume path of
// server.backup, whose result must carry a readiness assertion when the
// server ends ready.
func TestBuildReadinessAssertionAcceptsAResumedBackup(t *testing.T) {
	schemas := workflowTestSchemas(t)
	operation, server, step := readinessFixture(schemas.ProtocolVersion())
	operation.OperationType = "server.backup"
	if _, err := buildReadinessAssertionAt(schemas, operation, server, step.StepID, time.Minute, readinessFixtureNow()); err != nil {
		t.Fatalf("resumed backup readiness evidence was refused: %v", err)
	}
}
