package proxmoxhosting

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

const vectorPattern = "../../protocol/conformance/test-vectors/hosting-instance-%s-*.json"

// powerVector is a published hosting.instance.start or stop vector.
type powerVector struct {
	Input struct {
		Action       string `json:"action"`
		HostingInput struct {
			InstanceRef externalRef `json:"instance_ref"`
		} `json:"hosting_input"`
		HostingOutput powerOutput `json:"hosting_output"`
	} `json:"input"`
	Expected struct {
		TargetBound               bool `json:"target_bound"`
		CompletionConfirmed       bool `json:"completion_confirmed"`
		UnknownRequiresInspection bool `json:"unknown_requires_inspection"`
		ResultRequiresInspection  bool `json:"result_requires_inspection"`
	} `json:"expected"`
}

// powerRoutes is what one action uses on the scripted Proxmox host.
type powerRoutes struct {
	capability, send, task, upid string
	before                       reply
}

// The vectors name a synthetic adapter, instances and provider operations.
// This adapter accepts only its enrolled guest's ID and reports Proxmox tasks,
// so each synthetic name stands for a real one here.
var vectorNames = strings.NewReplacer(
	`"hosting.example"`, `"`+testAdapterID+`"`,
	`"instance-paper-021"`, `"pve01/101"`, `"different-instance"`, `"pve01/102"`,
	`"operation"`, `"task"`, `"host-op-start-021"`, `"`+startUPID+`"`, `"host-op-stop-021"`, `"`+stopUPID+`"`,
)

// TestPublishedPowerVectors runs the published hosting.instance.start and stop
// vectors through the adapter. Proxmox is scripted to behave as the published
// result describes, and the adapter must report that result. When Proxmox
// answers for another guest, the adapter reports outcome_unknown for the
// requested one instead of passing on the other guest's completion.
func TestPublishedPowerVectors(t *testing.T) {
	actions := map[string]powerRoutes{
		"start": {capabilityStart, startPath, startTask, startUPID, stopped},
		"stop":  {capabilityStop, stopPath, stopTask, stopUPID, running},
	}
	for action, routes := range actions {
		paths, err := filepath.Glob(fmt.Sprintf(vectorPattern, action))
		if err != nil || len(paths) != 4 {
			t.Fatalf("published %s vectors = %q, %v, want 4", action, paths, err)
		}
		for _, path := range paths {
			t.Run(strings.TrimSuffix(filepath.Base(path), ".json"), func(t *testing.T) {
				t.Parallel()
				vector := loadPowerVector(t, path, action)
				f := newFixture(t, testCredentials{}, vector.script(t, routes))
				if vector.Input.HostingOutput.Outcome == adapter.OutcomeAccepted {
					// One look at the running task is enough.
					f.adapter.config.TaskWait, f.adapter.config.PollInterval = time.Second, time.Minute
				}
				want, retryCalls := vector.want(t, routes)
				f.checkPower(t, action, routes.capability, want)
				f.checkRetry(t, routes.capability, want.outcome, retryCalls)
			})
		}
	}
}

func loadPowerVector(t *testing.T, path, action string) powerVector {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var vector powerVector
	if err := json.Unmarshal([]byte(vectorNames.Replace(string(raw))), &vector); err != nil {
		t.Fatal(err)
	}
	enrolled := externalRef{testAdapterID, testEnv, resourceKind, "pve01/101"}
	if vector.Input.Action != action || vector.Input.HostingInput.InstanceRef != enrolled {
		t.Fatalf("vector asks to %s %+v, want %s %+v", vector.Input.Action, vector.Input.HostingInput.InstanceRef, action, enrolled)
	}
	return vector
}

// script makes Proxmox behave as the published result describes: the reply is
// lost, the task still runs, or it finished and the guest, or another one,
// shows the published state.
func (v powerVector) script(t *testing.T, routes powerRoutes) map[string][]reply {
	t.Helper()
	published := v.Input.HostingOutput
	script := map[string][]reply{statusPath: {routes.before}, routes.send: {ok(`{"data":"` + routes.upid + `"}`)}}
	switch published.Outcome {
	case adapter.OutcomeUnknown:
		script[routes.send] = []reply{lost}
		return script
	case adapter.OutcomeAccepted:
		script[routes.task] = []reply{taskReply(routes.upid, "101", "running", "")}
	case adapter.OutcomeCompleted:
		script[routes.task] = []reply{finished(routes.upid)}
	default:
		t.Fatalf("vector has unexpected outcome %q", published.Outcome)
	}
	guest, found := map[string]reply{stateActive: running, stateStopped: stopped}[published.State]
	if !found {
		t.Fatalf("vector has unexpected state %q", published.State)
	}
	vmid := strings.TrimPrefix(published.InstanceRef.ExternalID, "pve01/")
	guest.body = strings.Replace(guest.body, `"vmid":101`, `"vmid":`+vmid, 1)
	script[statusPath] = append(script[statusPath], guest)
	return script
}

// want is the adapter's result and the requests a retry may make: it looks at
// the task and the guest, and never sends the action again.
func (v powerVector) want(t *testing.T, routes powerRoutes) (want wantPower, retryCalls []string) {
	t.Helper()
	published, action := v.Input.HostingOutput, v.Input.Action
	want = wantPower{outcome: published.Outcome, state: published.State, upid: routes.upid,
		calls: []string{statusPath, tasksPath, routes.send, routes.task, statusPath}}
	retryCalls = []string{routes.task, statusPath}
	switch {
	case !v.Expected.TargetBound:
		want.outcome, want.state = adapter.OutcomeUnknown, stateUnknown
		want.diagnostic = "the " + action + " request is unresolved and the guest could not be read"
	case v.Expected.CompletionConfirmed:
		retryCalls = []string{statusPath}
	case v.Expected.UnknownRequiresInspection:
		want.upid, want.diagnostic = "", "the reply to the "+action+" request was lost or unclear"
		want.calls, retryCalls = []string{statusPath, tasksPath, routes.send}, []string{tasksPath, statusPath}
	default:
		want.diagnostic = taskStillRuns
	}
	v.checkExpected(t, want)
	return want, retryCalls
}

// checkExpected ties the wanted result to the vector's expected fields.
func (v powerVector) checkExpected(t *testing.T, want wantPower) {
	t.Helper()
	if (want.outcome == adapter.OutcomeCompleted) != v.Expected.CompletionConfirmed {
		t.Fatalf("outcome %s, but the vector says completion confirmed %v", want.outcome, v.Expected.CompletionConfirmed)
	}
	inspect := v.Expected.UnknownRequiresInspection || v.Expected.ResultRequiresInspection
	if (want.outcome == adapter.OutcomeUnknown) != inspect {
		t.Fatalf("outcome %s, but the vector says inspection required %v", want.outcome, inspect)
	}
	if ref := v.Input.HostingOutput.ProviderOperationRef; ref != nil && *ref != (externalRef{testAdapterID, testEnv, taskResourceKind, want.upid}) {
		t.Fatalf("vector's provider operation = %+v, want task %s", *ref, want.upid)
	}
}

func (f *fixture) checkRetry(t *testing.T, capability string, outcome adapter.Outcome, calls []string) {
	t.Helper()
	response, err := f.invoke(capability)
	if err != nil || response.Result.Outcome != outcome {
		t.Fatalf("retry = %s, %v, want %s", response.Result.Outcome, err, outcome)
	}
	f.checkCalls(t, "retry", calls...)
}
