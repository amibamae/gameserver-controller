package controllerruntime_test

import (
	"testing"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
)

func TestOutageRefusalsProved(t *testing.T) {
	refusal := func(capability string, before int) runtime.ManagementReferenceRefusal {
		return runtime.ManagementReferenceRefusal{Capability: capability, CallsBefore: before}
	}
	create := "hosting.instance.create"
	stoppedAfterStart := []string{"execution.unit.create", "execution.unit.inspect"}
	tests := []struct {
		name      string
		refused   string
		refusals  []runtime.ManagementReferenceRefusal
		execution []string
		want      string
	}{
		{"one refusal", create, []runtime.ManagementReferenceRefusal{refusal(create, 0)}, nil, ""},
		{"never refused", create, nil, nil, "hosting.instance.create was refused 0 times, want once"},
		{"another call refused", create, []runtime.ManagementReferenceRefusal{refusal("game.restore", 0)}, nil,
			"hosting.instance.create was refused 1 times, want once"},
		{"retried write", create, []runtime.ManagementReferenceRefusal{refusal(create, 0), refusal(create, 0)}, nil,
			"hosting.instance.create was refused 2 times, want once"},
		{"proved restart", "execution.unit.start",
			[]runtime.ManagementReferenceRefusal{refusal("execution.unit.start", 1), refusal("execution.unit.start", 2)}, stoppedAfterStart, ""},
		{"blind restart", "execution.unit.start",
			[]runtime.ManagementReferenceRefusal{refusal("execution.unit.start", 1), refusal("execution.unit.start", 1)}, stoppedAfterStart,
			"execution.unit.start was refused 2 times, want once, or twice with one unit inspection between"},
		{"restart after two inspections", "execution.unit.start",
			[]runtime.ManagementReferenceRefusal{refusal("execution.unit.start", 0), refusal("execution.unit.start", 2)}, stoppedAfterStart,
			"execution.unit.start was refused 2 times, want once, or twice with one unit inspection between"},
		{"refusals out of order", "execution.unit.start",
			[]runtime.ManagementReferenceRefusal{refusal("execution.unit.start", 2), refusal("execution.unit.start", 1)}, stoppedAfterStart,
			"execution.unit.start was refused 2 times, want once, or twice with one unit inspection between"},
		{"refusal past the call log", "execution.unit.start",
			[]runtime.ManagementReferenceRefusal{refusal("execution.unit.start", 1), refusal("execution.unit.start", 3)}, stoppedAfterStart,
			"execution.unit.start was refused 2 times, want once, or twice with one unit inspection between"},
		{"three starts", "execution.unit.start",
			[]runtime.ManagementReferenceRefusal{refusal("execution.unit.start", 1), refusal("execution.unit.start", 2), refusal("execution.unit.start", 2)},
			stoppedAfterStart, "execution.unit.start was refused 3 times, want once, or twice with one unit inspection between"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := outageRefusalsProved(test.refused, test.refusals, test.execution)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != test.want {
				t.Fatalf("outageRefusalsProved() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestOutageHoldCode(t *testing.T) {
	for refused, want := range map[string]string{
		"hosting.instance.create": "core.reconciliation.operator_required",
		"game.restore":            "core.reconciliation.operator_required",
		"execution.unit.start":    "core.operation.retry_limit",
	} {
		if got := outageHoldCode(refused); got != want {
			t.Errorf("outageHoldCode(%q) = %q, want %q", refused, got, want)
		}
	}
}
