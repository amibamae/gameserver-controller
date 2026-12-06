package main

import "testing"

func TestCancellationLifecycleEffectRejectsImpossibleCases(t *testing.T) {
	for _, test := range []struct {
		name  string
		value map[string]any
		want  string
	}{
		{
			name:  "define is never cancellable",
			value: map[string]any{"case_id": "c1", "operation_type": "server.define", "steps_remaining": true},
			want:  `cancellation case "c1": server.define is not cancellable`,
		},
		{
			name: "step outcome is neither confirmed nor unknown",
			value: map[string]any{"case_id": "c2", "operation_type": "server.start", "steps_remaining": true,
				"dispatched_mutating_steps": []any{map[string]any{"capability": "execution.unit.start", "outcome": "failed"}}},
			want: `cancellation case "c2": step outcome must be confirmed or unknown`,
		},
		{
			name: "destroy past its point of no return",
			value: map[string]any{"case_id": "c3", "operation_type": "server.destroy", "steps_remaining": true,
				"lifecycle_at_cancellation": "destroying",
				"dispatched_mutating_steps": []any{map[string]any{"capability": "hosting.instance.destroy", "outcome": "confirmed"}}},
			want: `cancellation case "c3": server.destroy has passed its point of no return`,
		},
		{
			name: "return to a state with no listed transition",
			value: map[string]any{"case_id": "c4", "operation_type": "server.restore", "steps_remaining": true,
				"lifecycle_before_operation": "ready", "lifecycle_at_cancellation": "restoring"},
			want: `cancellation case "c4": no transition from "restoring" to "ready"`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := map[string]any{"input": map[string]any{"evaluations": []any{test.value}}}
			output, err := evaluateOperationsCancellationLifecycleEffect(fixture)
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
			if output != nil {
				t.Errorf("output = %v, want nil", output)
			}
		})
	}
}

func TestCancellationLifecycleEffectAfterAConfirmedMutationFails(t *testing.T) {
	effect, err := cancellationLifecycleEffect(map[string]any{
		"case_id": "c5", "operation_type": "server.restore", "steps_remaining": true,
		"lifecycle_before_operation": "stopped", "lifecycle_at_cancellation": "restoring",
		"dispatched_mutating_steps": []any{map[string]any{"capability": "storage.object.get", "outcome": "confirmed"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if effect["server_lifecycle_state"] != "failed" || effect["operation_status"] != "cancelled" || effect["partial_effects_visible"] != true {
		t.Fatalf("effect = %v, want a cancelled operation that leaves the server failed with effects visible", effect)
	}
}
