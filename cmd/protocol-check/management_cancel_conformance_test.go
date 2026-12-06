package main

import "testing"

func TestCancelDecisionRejectsInconsistentFixtureOperations(t *testing.T) {
	for _, test := range []struct {
		name      string
		operation map[string]any
		want      string
	}{
		{
			name:      "unknown status",
			operation: map[string]any{"operation_id": "op-1", "operation_type": "server.start", "status": "paused"},
			want:      `cancel fixture operation "op-1" has unknown status "paused"`,
		},
		{
			name: "point of no return on an operation without one",
			operation: map[string]any{"operation_id": "op-2", "operation_type": "server.provision", "status": "running",
				"point_of_no_return_dispatched": true},
			want: `cancel fixture operation "op-2" of type "server.provision" has no point of no return`,
		},
		{
			name:      "requested status without a recorded request",
			operation: map[string]any{"operation_id": "op-3", "operation_type": "server.stop", "status": "cancellation_requested"},
			want:      `cancel fixture operation "op-3" is cancellation_requested without cancellation_requested_at`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := map[string]any{"input": map[string]any{"operations": []any{test.operation}}}
			output, err := evaluateManagementCancelDecision(nil, fixture)
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
			if output != nil {
				t.Errorf("output = %v, want nil", output)
			}
		})
	}
}

func TestCancelDecisionChecksAuthorizationBeforeTheRecordedRequest(t *testing.T) {
	operation := &cancelFixtureOperation{operationType: "server.start", environment: "staging", server: "s1",
		status: "cancelled", requested: true}
	inspectOnly := map[[3]string]bool{{"server.inspect", "staging", "s1"}: true}
	if got := decideCancel(operation, inspectOnly); got["status"] != jsonInt(403) || got["error_code"] != "core.authorization.denied" {
		t.Fatalf("repeat without the operation permission = %v, want 403 core.authorization.denied", got)
	}
	inspectOnly[[3]string{"server.start", "staging", "s1"}] = true
	got := decideCancel(operation, inspectOnly)
	if got["status"] != jsonInt(202) || got["cancellation_recorded"] != false || got["resulting_status"] != "cancelled" {
		t.Fatalf("authorized repeat = %v, want 202 with the recorded cancelled outcome and no write", got)
	}
}
