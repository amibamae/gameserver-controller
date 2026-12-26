package workflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// Requirement (protocol/operation-catalog.md, server.recover): the runtime is
// replaced, and the backend is registered only after fresh readiness of the
// new runtime. Vectors: typed-recover-*.json.
//
// This controller derives the result from recorded step evidence, so each
// published result is written into the steps of a completed recovery and runs
// through the completion check at the vector's completion time.

type publishedRecoverVector struct {
	Input struct {
		Operation store.OperationRecord `json:"recover_operation"`
	} `json:"input"`
	Expected map[string]bool `json:"expected"`
}

type publishedRecoverData struct {
	PreviousRuntimeID string `json:"previous_runtime_id"`
	RuntimeID         string `json:"runtime_id"`
	Drain             struct {
		ObservedAt string `json:"observed_at"`
	} `json:"proxy_drain"`
	Save struct {
		SavedAt    string `json:"saved_at"`
		ObservedAt string `json:"observed_at"`
	} `json:"game_save"`
	Restart struct {
		ObservedAt string `json:"observed_at"`
	} `json:"restart"`
	Readiness    registeredAssertion `json:"readiness_assertion"`
	Registration struct {
		ObservedAt string `json:"observed_at"`
	} `json:"proxy_registration"`
}

func loadPublishedRecoverData(t *testing.T, name string) (publishedRecoverVector, publishedRecoverData) {
	t.Helper()
	var vector publishedRecoverVector
	loadPublishedResultVector(t, name, &vector)
	var result struct {
		Data publishedRecoverData `json:"operation_data"`
	}
	if err := json.Unmarshal(vector.Input.Operation.Result, &result); err != nil {
		t.Fatal(err)
	}
	return vector, result.Data
}

// setRecoverEvidence replaces fields of one step's recorded output.
func setRecoverEvidence(t *testing.T, operation *store.OperationRecord, stepID string, fields map[string]any) {
	t.Helper()
	for i := range operation.Steps {
		if operation.Steps[i].StepID == stepID {
			operation.Steps[i].Output = withJSONFields(t, operation.Steps[i].Output, fields)
			return
		}
	}
	t.Fatalf("recovery has no step %q", stepID)
}

func withJSONFields(t *testing.T, raw json.RawMessage, fields map[string]any) json.RawMessage {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	for name, value := range fields {
		document[name] = value
	}
	edited, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return edited
}

// recordPublishedRecovery writes the published evidence into a completed
// recovery. Names stay the fixture's; runtimes and times are the vector's.
func recordPublishedRecovery(t *testing.T, operation *store.OperationRecord, data publishedRecoverData) {
	t.Helper()
	setRecoverEvidence(t, operation, recoverInspectRuntimeStep, map[string]any{"runtime_id": data.PreviousRuntimeID})
	setRecoverEvidence(t, operation, recoverDrainStep, map[string]any{"observed_at": data.Drain.ObservedAt})
	setRecoverEvidence(t, operation, recoverSaveStep, map[string]any{"saved_at": data.Save.SavedAt, "observed_at": data.Save.ObservedAt})
	setRecoverEvidence(t, operation, recoverRestartStep, map[string]any{
		"previous_runtime_id": data.PreviousRuntimeID, "runtime_id": data.RuntimeID, "observed_at": data.Restart.ObservedAt})
	setRecoverEvidence(t, operation, recoverVerifyRuntimeStep, map[string]any{"runtime_id": data.RuntimeID})
	setRecoverEvidence(t, operation, recoverReadinessStep, map[string]any{"runtime_id": data.RuntimeID, "observed_at": data.Readiness.ObservedAt,
		"check_results": readinessChecksAt(t, operationStep(*operation, recoverReadinessStep).Output, data.Readiness.ObservedAt)})
	setRecoverEvidence(t, operation, recoverRegisterStep, map[string]any{"observed_at": data.Registration.ObservedAt})
	dispatched := mustParseTime(data.Restart.ObservedAt)
	for i := range operation.Steps {
		step := &operation.Steps[i]
		switch step.StepID {
		case recoverReadinessStep:
			step.StartedAt = &dispatched
		case recoverRegisterStep:
			assertion := withJSONFields(t, stepField(step.ResolvedInput, "readiness_assertion"),
				map[string]any{"observed_at": data.Readiness.ObservedAt, "expires_at": data.Readiness.ExpiresAt})
			step.ResolvedInput = withJSONFields(t, step.ResolvedInput, map[string]any{"readiness_assertion": assertion})
		}
	}
}

func readinessChecksAt(t *testing.T, output json.RawMessage, observedAt string) []map[string]any {
	t.Helper()
	var checks []map[string]any
	if err := json.Unmarshal(stepField(output, "check_results"), &checks); err != nil {
		t.Fatal(err)
	}
	for _, check := range checks {
		check["observed_at"] = observedAt
	}
	return checks
}

func TestPublishedRecoverResultVectors(t *testing.T) {
	for name, want := range map[string]string{
		"typed-recover-result.json":                    "",
		"typed-recover-same-runtime.json":              "drain, game save, clean restart and new runtime were not all confirmed",
		"typed-recover-register-before-readiness.json": "backend registration was observed before the readiness of the new runtime",
	} {
		t.Run(name, func(t *testing.T) {
			vector, data := loadPublishedRecoverData(t, name)
			proven, published := vector.Expected["recovery_proven"]
			if !published || proven != (want == "") {
				t.Fatalf("recovery_proven = %v (published: %v)", proven, published)
			}
			f := newRecoverFixture(t)
			operation := f.run(t).Record
			recordPublishedRecovery(t, &operation, data)
			f.workflow.now = func() time.Time { return *vector.Input.Operation.CompletedAt }
			requireErrorText(t, f.workflow.ValidateCompletion(context.Background(), operation), want)
		})
	}
}

func requireErrorText(t *testing.T, err error, want string) {
	t.Helper()
	got := ""
	if err != nil {
		got = err.Error()
	}
	if got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}

// TestServerRecoverRefusesAnOldRegistrationObservation has the proxy answer
// the registration with an observation from before the recovery.
func TestServerRecoverRefusesAnOldRegistrationObservation(t *testing.T) {
	f := newRecoverFixture(t)
	reply := recoverProxyReply("confirmed", "registered", "routable")
	reply.Output = withJSONFields(t, reply.Output, map[string]any{"observed_at": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)})
	f.script(t, f.proxy, "integration.proxy.backend.register", reply)
	settled := f.run(t)
	code, _ := operationError(t, settled.Record.Error)
	if settled.Record.Status != protocolstate.OperationFailed || code != "core.workflow.postcondition_unmet" {
		t.Fatalf("status/code = %s/%s", settled.Record.Status, code)
	}
	if state := f.server(t).LifecycleState; state != protocolstate.ServerDegraded {
		t.Fatalf("server state = %s, want degraded", state)
	}
	want := `"The proxy confirmed the backend registered, but server recovery was not proven; check the backend and the server before relying on them."`
	if got := string(stepField(settled.Record.Result, "outcome_summary")); got != want {
		t.Fatalf("failure summary = %s", got)
	}
}

// TestServerRecoverRequiresOrderedEvidence moves one evidence time of the
// published accepted recovery at a time.
func TestServerRecoverRequiresOrderedEvidence(t *testing.T) {
	_, published := loadPublishedRecoverData(t, "typed-recover-result.json")
	f := newRecoverFixture(t)
	completed := f.run(t).Record
	now := mustParseTime("2026-11-06T07:32:10Z")
	for _, test := range []struct {
		name string
		edit func(*publishedRecoverData)
		want string
	}{
		{"published", func(*publishedRecoverData) {}, ""},
		{"all stages at one time", func(d *publishedRecoverData) {
			at := d.Readiness.ObservedAt
			d.Drain.ObservedAt, d.Save.SavedAt, d.Restart.ObservedAt, d.Registration.ObservedAt = at, at, at, at
		}, ""},
		{"registered at completion", func(d *publishedRecoverData) { d.Registration.ObservedAt = "2026-11-06T07:32:10Z" }, ""},
		{"save before drain", func(d *publishedRecoverData) { d.Save.SavedAt = "2026-11-06T07:29:59Z" },
			"game save was observed before the backend drain"},
		{"restart before save", func(d *publishedRecoverData) { d.Restart.ObservedAt = "2026-11-06T07:30:19Z" },
			"clean restart was observed before the game save"},
		{"readiness before restart", func(d *publishedRecoverData) { d.Readiness.ObservedAt = "2026-11-06T07:31:09Z" },
			"readiness of the new runtime was observed before the clean restart"},
		{"registration just before readiness", func(d *publishedRecoverData) { d.Registration.ObservedAt = "2026-11-06T07:31:59.999Z" },
			"backend registration was observed before the readiness of the new runtime"},
		{"registration when the assertion expires", func(d *publishedRecoverData) { d.Readiness.ExpiresAt = d.Registration.ObservedAt },
			"backend registration was not observed before its readiness assertion expired"},
		{"unreadable expiry", func(d *publishedRecoverData) { d.Readiness.ExpiresAt = "later" },
			"backend registration was not observed before its readiness assertion expired"},
		{"registration in the future", func(d *publishedRecoverData) { d.Registration.ObservedAt = "2026-11-06T07:32:10.001Z" },
			"backend registration was observed in the future"},
		{"unreadable drain time", func(d *publishedRecoverData) { d.Drain.ObservedAt = "" },
			"backend drain has no valid observation time"},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := published
			test.edit(&data)
			operation := completed
			operation.Steps = append([]store.OperationStep(nil), completed.Steps...)
			recordPublishedRecovery(t, &operation, data)
			requireErrorText(t, checkRecoverOrder(operation, now), test.want)
		})
	}
}

func TestServerRecoverOrderRequiresASentAssertion(t *testing.T) {
	requireErrorText(t, checkRecoverOrder(store.OperationRecord{}, time.Now()), "registration carries no readiness assertion")
}

// TestServerRecoverChecksOrderBeforeRegistration gives one stage a time
// behind the stage before it. The recovery must stop before routing returns,
// and leave the server degraded, a state server.recover can start from.
func TestServerRecoverChecksOrderBeforeRegistration(t *testing.T) {
	const drained = `"Server recovery did not complete; the backend stays drained until fresh readiness of a new runtime is proven."`
	ahead := map[string]any{"observed_at": time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano)}
	for _, test := range []struct {
		name    string
		script  func(*testing.T, *recoverFixture)
		message string
	}{
		{"drain ahead of the save", func(t *testing.T, f *recoverFixture) {
			reply := recoverProxyReply("confirmed", "draining", "not_routable")
			reply.Output = withJSONFields(t, reply.Output, ahead)
			f.script(t, f.proxy, "integration.proxy.backend.drain", reply)
		}, "The recovery evidence is out of order (game save was observed before the backend drain); the backend stays drained."},
		{"restart ahead of the readiness", func(t *testing.T, f *recoverFixture) {
			reply := recoverRestartReply()
			reply.Output = withJSONFields(t, reply.Output, ahead)
			f.script(t, f.execution, "execution.unit.restart", reply)
		}, "The recovery evidence is out of order (readiness of the new runtime was observed before the clean restart); the backend stays drained."},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newRecoverFixture(t)
			test.script(t, f)
			settled := f.run(t)
			code, message := operationError(t, settled.Record.Error)
			if settled.Record.Status != protocolstate.OperationFailed || code != "core.safety.precondition_unmet" || message != test.message {
				t.Fatalf("status/code/message = %s/%s/%q", settled.Record.Status, code, message)
			}
			requireRestartedOnceNeverRegistered(t, f, protocolstate.ServerDegraded)
			if attempts, err := f.store.RecoveryAttempts(startTestEnvID, startTestServerID); err != nil || len(attempts) != 1 {
				t.Fatalf("recovery attempts = %#v, %v; want 1", attempts, err)
			}
			if got := string(stepField(settled.Record.Result, "outcome_summary")); got != drained {
				t.Fatalf("failure summary = %s", got)
			}
		})
	}
}

// TestServerRecoverFailureSummaryDoesNotClaimAnUnconfirmedDrain covers the
// failures after which the backend may be routable.
func TestServerRecoverFailureSummaryDoesNotClaimAnUnconfirmedDrain(t *testing.T) {
	for _, test := range []struct {
		name, capability string
		reply            func() fakeadapter.Reply
		want             string
		partial          string
	}{
		{"drain rejected", "integration.proxy.backend.drain", func() fakeadapter.Reply { return recoverProxyReply("rejected", "registered", "routable") },
			`"Server recovery stopped because the proxy rejected the backend drain; this recovery changed nothing, and no game save or restart was issued."`, "false"},
		{"drain rejected but reported draining", "integration.proxy.backend.drain", func() fakeadapter.Reply { return recoverProxyReply("rejected", "draining", "not_routable") },
			`"Server recovery stopped because the proxy rejected the backend drain; this recovery changed nothing, and no game save or restart was issued."`, "false"},
		{"registration rejected", "integration.proxy.backend.register", func() fakeadapter.Reply { return recoverProxyReply("rejected", "registered", "routable") },
			`"Server recovery did not complete, and the proxy did not confirm the backend registration it was sent; check whether the proxy routes players to the backend."`, "true"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newRecoverFixture(t)
			f.script(t, f.proxy, test.capability, test.reply())
			settled := f.run(t)
			if settled.Record.Status != protocolstate.OperationFailed {
				t.Fatalf("status = %s, want failed", settled.Record.Status)
			}
			if got := string(stepField(settled.Record.Result, "outcome_summary")); got != test.want {
				t.Fatalf("failure summary = %s", got)
			}
			if got := string(stepField(settled.Record.Result, "partial")); got != test.partial {
				t.Fatalf("partial = %s, want %s", got, test.partial)
			}
		})
	}
}

// TestServerRecoverCompletionUsesTheWorkflowClock pins which clock decides
// that a registration lies in the future.
func TestServerRecoverCompletionUsesTheWorkflowClock(t *testing.T) {
	f := newRecoverFixture(t)
	operation := f.run(t).Record
	vector, data := loadPublishedRecoverData(t, "typed-recover-result.json")
	data.Registration.ObservedAt = vector.Input.Operation.CompletedAt.Add(time.Millisecond).Format(time.RFC3339Nano)
	recordPublishedRecovery(t, &operation, data)
	f.workflow.now = func() time.Time { return *vector.Input.Operation.CompletedAt }
	requireErrorText(t, f.workflow.ValidateCompletion(context.Background(), operation), "backend registration was observed in the future")
}
