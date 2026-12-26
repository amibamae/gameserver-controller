package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	recoverTestRegister = "integration.proxy.backend.register"
	recoverTestInspect  = "integration.proxy.backend.inspect"
)

// newRegisterFixture is the recovery fixture with a proxy that also
// advertises inspections, and with the registration reply under test.
func newRegisterFixture(t *testing.T, registration fakeadapter.Reply, inspections ...adapter.Capability) *recoverFixture {
	t.Helper()
	f := newRecoverFixture(t)
	capabilities := append(f.proxy.Descriptor().Capabilities, inspections...)
	f.proxy = fakeadapter.New(recoverTestDescriptor(recoverTestProxy, adapter.CategoryIntegration, f.schemas.ProtocolVersion(), capabilities...))
	f.registerAdapters(t, map[string]adapter.Implementation{
		"hosting.fake": f.hosting, "execution.fake": f.execution, "game.paper": f.stamped, recoverTestProxy: f.proxy,
	})
	f.workflow = f.newWorkflow(t, f.store)
	f.scriptHappyPath(t)
	f.script(t, f.proxy, recoverTestRegister, registration)
	return f
}

func recoverInspectDeclaration() adapter.Capability {
	return recoverTestCapability(recoverTestInspect, "7", "integrations:proxy-backend-inspect", false, "1.0.0")
}

// acceptedRegistration is the adapter's answer when the plugin registered
// the backend but its one health probe missed.
func acceptedRegistration() fakeadapter.Reply {
	reply := recoverProxyReply("accepted", "registered", "not_routable")
	reply.Outcome = adapter.OutcomeAccepted
	return reply
}

func lostRegistration() fakeadapter.Reply {
	return fakeadapter.Reply{Err: &adapter.InvocationError{MayHaveSideEffects: true, Cause: context.DeadlineExceeded}}
}

func unknownRegistration() fakeadapter.Reply {
	reply := recoverProxyReply("outcome_unknown", "unknown", "unknown")
	reply.Outcome = adapter.OutcomeUnknown
	return reply
}

func backendReplyAt(target, state, routability, observedAt string) fakeadapter.Reply {
	return completedReply(fmt.Sprintf(`{"target":%s,"registration_state":%q,"routability":%q,"active_session_count":0,"observed_at":%q}`,
		target, state, routability, observedAt))
}

func backendReply(state, routability string) fakeadapter.Reply {
	return backendReplyAt(recoverTestProxyTarget, state, routability, recoverTimestamp())
}

// runRegister accepts the operation and runs it until the accepted
// registration waits.
func (f *recoverFixture) runRegister(t *testing.T) *Engine {
	t.Helper()
	accepted := f.accept(t)
	engine := f.engine(t, f.store, f.workflow)
	waiting, err := engine.Run(context.Background(), accepted.Record.OperationID)
	if err != nil || waiting.Record.Status != protocolstate.OperationWaiting {
		t.Fatalf("run with accepted registration = %s, %v; want waiting: %s", waiting.Record.Status, err, waiting.Record.Error)
	}
	f.requireInspections(t, 0)
	return engine
}

func (f *recoverFixture) requireRun(t *testing.T, engine *Engine, want protocolstate.OperationStatus) store.OperationRecord {
	t.Helper()
	settled, err := engine.Run(context.Background(), f.operation.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	f.requireSettled(t, settled.Record, want)
	return settled.Record
}

// requireSettled checks the status, the operator message and that every
// mutation was sent exactly once.
func (f *recoverFixture) requireSettled(t *testing.T, record store.OperationRecord, want protocolstate.OperationStatus) {
	t.Helper()
	if record.Status != want {
		t.Fatalf("status = %s (error %s), want %s", record.Status, record.Error, want)
	}
	if want == protocolstate.OperationNeedsOperator {
		code, message := operationError(t, record.Error)
		if code != "core.reconciliation.operator_required" || message != "Automatic reconciliation cannot safely determine the external outcome." {
			t.Fatalf("suspension = %s: %s", code, message)
		}
	}
	for _, capability := range []string{recoverTestRegister, "execution.unit.restart", "game.save.request", "integration.proxy.backend.drain"} {
		if got := f.log.count(capability); got != 1 {
			t.Fatalf("%s calls = %d, want exactly 1", capability, got)
		}
	}
	f.requireNoHostingMutation(t)
}

func (f *recoverFixture) requireInspections(t *testing.T, want int) {
	t.Helper()
	if got := f.log.count(recoverTestInspect); got != want {
		t.Fatalf("inspect calls = %d, want %d", got, want)
	}
}

type registerInspection struct {
	name  string
	reply fakeadapter.Reply
	want  protocolstate.OperationStatus
}

func registerInspections(t *testing.T) []registerInspection {
	t.Helper()
	unfinished := backendReply("registered", "routable")
	unfinished.Outcome = adapter.OutcomeAccepted
	otherResponse := backendReply("registered", "routable")
	otherResponse.ResponseID = "another-request"
	other := func(old, changed string) string {
		target := strings.Replace(recoverTestProxyTarget, old, changed, 1)
		if target == recoverTestProxyTarget {
			t.Fatalf("target does not contain %s", old)
		}
		return target
	}
	otherBackend := other(recoverTestBackend, "another-backend")
	otherServer := other(`"server_id":"start-test"`, `"server_id":"another"`)
	otherInstance := other(`"external_id":"`, `"external_id":"another-`)
	const operator = protocolstate.OperationNeedsOperator
	return []registerInspection{
		{"routable", backendReply("registered", "routable"), protocolstate.OperationSucceeded},
		{"not routable yet", backendReply("registered", "not_routable"), protocolstate.OperationWaiting},
		{"registered with unknown routability", backendReply("registered", "unknown"), operator},
		{"unregistered", backendReply("unregistered", "not_routable"), operator},
		{"draining", backendReply("draining", "not_routable"), operator},
		{"unknown", backendReply("unknown", "unknown"), operator},
		{"unknown but not routable", backendReply("unknown", "not_routable"), operator},
		{"another backend", backendReplyAt(otherBackend, "registered", "routable", recoverNow), operator},
		{"another server", backendReplyAt(otherServer, "registered", "routable", recoverNow), operator},
		{"another instance", backendReplyAt(otherInstance, "registered", "routable", recoverNow), operator},
		{"another instance not routable", backendReplyAt(otherInstance, "registered", "not_routable", recoverNow), operator},
		{"malformed output", completedReply(`{"target":` + recoverTestProxyTarget + `,"registration_state":"registered","routability":"routable"}`), operator},
		{"contradictory output", backendReply("draining", "routable"), operator},
		{"inspection not completed", unfinished, operator},
		{"response to another request", otherResponse, operator},
		{"adapter error", fakeadapter.Reply{Err: errors.New("proxy unavailable")}, operator},
	}
}

// TestServerRecoverRegisterReconciledByInspection answers each kind of
// uncertain registration with one backend inspection.
func TestServerRecoverRegisterReconciledByInspection(t *testing.T) {
	registrations := map[string]fakeadapter.Reply{
		"accepted": acceptedRegistration(), "reply lost": lostRegistration(), "outcome unknown": unknownRegistration(),
	}
	for name, registration := range registrations {
		for _, test := range registerInspections(t) {
			t.Run(name+"/"+test.name, func(t *testing.T) {
				t.Parallel()
				f := newRegisterFixture(t, registration, recoverInspectDeclaration())
				f.script(t, f.proxy, recoverTestInspect, test.reply)
				engine := f.engine(t, f.store, f.workflow)
				operationID := f.accept(t).Record.OperationID
				// An accepted registration waits for the next run; an unknown
				// one is reconciled by the same run.
				if name == "accepted" {
					if _, err := engine.Run(context.Background(), operationID); err != nil {
						t.Fatal(err)
					}
				}
				f.requireRun(t, engine, test.want)
				f.requireInspections(t, 1)
			})
		}
	}
}

// TestServerRecoverRegisterCompletesFromInspection pins the inspection
// request and the completed output and result.
func TestServerRecoverRegisterCompletesFromInspection(t *testing.T) {
	f := newRegisterFixture(t, acceptedRegistration(), recoverInspectDeclaration())
	engine := f.runRegister(t)
	f.script(t, f.proxy, recoverTestInspect, backendReply("registered", "routable"))
	record := f.requireRun(t, engine, protocolstate.OperationSucceeded)

	calls := f.proxy.Calls()
	inspect := calls[len(calls)-1].Params
	if inspect.Capability != recoverTestInspect || !equalJSON(inspect.Input, json.RawMessage(`{"target":`+recoverTestProxyTarget+`}`)) {
		t.Fatalf("inspection request = %s %s", inspect.Capability, inspect.Input)
	}
	if inspect.RequestContext.StepID != recoverRegisterStep || inspect.RequestContext.OperationID != f.operation.OperationID {
		t.Fatalf("inspection context = %#v", inspect.RequestContext)
	}
	step := operationStep(record, recoverRegisterStep)
	observedAt := stepField(step.Output, "observed_at")
	want := fmt.Sprintf(`{"target":%s,"request_outcome":"confirmed","registration_state":"registered","routability":"routable","observed_at":%s}`, recoverTestProxyTarget, observedAt)
	if step.Attempt != 1 || !equalJSON(step.Output, json.RawMessage(want)) {
		t.Fatalf("attempt = %d, output = %s, want %s", step.Attempt, step.Output, want)
	}
	if registered := stepField(stepField(stepField(record.Result, "operation_data"), "proxy_registration"), "observed_at"); !equalJSON(registered, observedAt) {
		t.Fatalf("result registration time = %s, want the inspection time %s", registered, observedAt)
	}
	if state := f.server(t).LifecycleState; state != protocolstate.ServerReady {
		t.Fatalf("server state = %s, want ready", state)
	}
}

// TestServerRecoverRegisterNeedsExactInspectCapability refuses to call a
// proxy that does not declare the read-only protocol inspection.
func TestServerRecoverRegisterNeedsExactInspectCapability(t *testing.T) {
	mutating := recoverInspectDeclaration()
	mutating.Mutating = true
	otherInput := recoverInspectDeclaration()
	otherInput.InputSchemaURI = strings.Replace(otherInput.InputSchemaURI, "backend-inspect", "backend-drain", 1)
	otherOutput := recoverInspectDeclaration()
	otherOutput.OutputSchemaURI = strings.Replace(otherOutput.OutputSchemaURI, "backend-inspect", "backend-register", 1)
	tests := map[string][]adapter.Capability{"missing": nil, "mutating": {mutating}, "other input schema": {otherInput}, "other output schema": {otherOutput}}
	for name, declared := range tests {
		t.Run(name, func(t *testing.T) {
			f := newRegisterFixture(t, acceptedRegistration(), declared...)
			engine := f.runRegister(t)
			if len(declared) > 0 {
				f.script(t, f.proxy, recoverTestInspect, backendReply("registered", "routable"))
			}
			f.requireRun(t, engine, protocolstate.OperationNeedsOperator)
			f.requireInspections(t, 0)
		})
	}
}

// registerTimes are the recorded times that bound a reconciliation.
type registerTimes struct{ dispatched, assertionExpires, readinessExpires time.Time }

func (f *recoverFixture) registerTimes(t *testing.T) registerTimes {
	t.Helper()
	record := f.storedOperation(t)
	step := operationStep(record, recoverRegisterStep)
	var expires, readiness time.Time
	if err := json.Unmarshal(stepField(stepField(step.ResolvedInput, "readiness_assertion"), "expires_at"), &expires); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stepField(operationStep(record, recoverReadinessStep).Output, "observed_at"), &readiness); err != nil {
		t.Fatal(err)
	}
	return registerTimes{dispatched: *step.StartedAt, assertionExpires: expires, readinessExpires: readiness.Add(recoverTestTTL)}
}

// inspectAt sets the controller clock and scripts one inspection observed
// at observedAt.
func (f *recoverFixture) inspectAt(t *testing.T, clock, observedAt time.Time, routability string) {
	t.Helper()
	f.workflow.now = func() time.Time { return clock }
	f.script(t, f.proxy, recoverTestInspect,
		backendReplyAt(recoverTestProxyTarget, "registered", routability, observedAt.UTC().Format(time.RFC3339Nano)))
}

type registerMoment func(registerTimes) time.Time

func afterDispatch(offset time.Duration) registerMoment {
	return func(times registerTimes) time.Time { return times.dispatched.Add(offset) }
}

func fromExpiry(offset time.Duration) registerMoment {
	return func(times registerTimes) time.Time { return times.assertionExpires.Add(offset) }
}

// TestServerRecoverRegisterObservationTimes moves the controller clock and
// the observation time across every bound.
func TestServerRecoverRegisterObservationTimes(t *testing.T) {
	const operator = protocolstate.OperationNeedsOperator
	tests := []struct {
		name            string
		clock, observed registerMoment
		routability     string
		want            protocolstate.OperationStatus
	}{
		{"observed at dispatch", afterDispatch(time.Second), afterDispatch(0), "routable", protocolstate.OperationSucceeded},
		{"observed before dispatch", afterDispatch(time.Second), afterDispatch(-1), "routable", operator},
		{"not routable before dispatch", afterDispatch(time.Second), afterDispatch(-1), "not_routable", operator},
		{"lagging within clock skew", afterDispatch(time.Minute), afterDispatch(30 * time.Second), "routable", protocolstate.OperationSucceeded},
		{"older than this inspection", afterDispatch(time.Minute), afterDispatch(30*time.Second - 1), "routable", operator},
		{"observed now", afterDispatch(time.Second), afterDispatch(time.Second), "routable", protocolstate.OperationSucceeded},
		{"observed in the future", afterDispatch(time.Second), afterDispatch(time.Second + 1), "routable", operator},
		{"not routable in the future", afterDispatch(time.Second), afterDispatch(time.Second + 1), "not_routable", operator},
		{"routable just before expiry", fromExpiry(-1), fromExpiry(-1), "routable", protocolstate.OperationSucceeded},
		{"routable exactly at expiry", fromExpiry(0), fromExpiry(0), "routable", operator},
		{"routable before expiry but read after it", fromExpiry(1), fromExpiry(-1), "routable", operator},
		{"not routable just before expiry", fromExpiry(-1), fromExpiry(-1), "not_routable", protocolstate.OperationWaiting},
		{"not routable exactly at expiry", fromExpiry(0), fromExpiry(0), "not_routable", operator},
		{"not routable before expiry but read after it", fromExpiry(1), fromExpiry(-1), "not_routable", operator},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newRegisterFixture(t, acceptedRegistration(), recoverInspectDeclaration())
			engine := f.runRegister(t)
			times := f.registerTimes(t)
			if !times.readinessExpires.After(times.assertionExpires.Add(1)) {
				t.Fatal("readiness must outlive the assertion for this test to isolate the assertion expiry")
			}
			f.inspectAt(t, test.clock(times), test.observed(times), test.routability)
			f.requireRun(t, engine, test.want)
			f.requireInspections(t, 1)
		})
	}
}

// lagEvidence reports every stage before the registration as observed lag ago.
func (f *recoverFixture) lagEvidence(t *testing.T, lag time.Duration) {
	t.Helper()
	at := time.Now().UTC().Add(-lag)
	lagged := func(reply fakeadapter.Reply) fakeadapter.Reply {
		reply.Output = bytes.ReplaceAll(reply.Output, []byte(recoverNow), []byte(at.Format(time.RFC3339Nano)))
		return reply
	}
	f.script(t, f.execution, "execution.unit.inspect",
		lagged(recoverUnitReply("running", recoverTestOldRuntime)), lagged(recoverUnitReply("running", recoverTestNewRuntime)))
	f.script(t, f.proxy, "integration.proxy.backend.drain", lagged(recoverProxyReply("confirmed", "draining", "not_routable")))
	f.script(t, f.game, "game.save.request", lagged(recoverSaveReply()))
	f.script(t, f.execution, "execution.unit.restart", lagged(recoverRestartReply()))
	f.stamped.readinessAt = func() time.Time { return at }
}

// TestServerRecoverRegisterChecksCompletionBeforeSuccess expires the
// readiness evidence shortly before the assertion. A routable backend then
// needs an operator; completing the step would fail the whole operation.
func TestServerRecoverRegisterChecksCompletionBeforeSuccess(t *testing.T) {
	f := newRegisterFixture(t, acceptedRegistration(), recoverInspectDeclaration())
	// Everything observed before the registration lags the controller by 20s,
	// within the skew allowance. The evidence stays in order, but the readiness evidence expires
	// before the assertion.
	f.lagEvidence(t, 20*time.Second)
	engine := f.runRegister(t)
	times := f.registerTimes(t)
	now := times.readinessExpires.Add(time.Second)
	if !now.Before(times.assertionExpires) {
		t.Fatal("readiness must expire before the assertion")
	}
	f.inspectAt(t, now, now, "routable")
	record := f.requireRun(t, engine, protocolstate.OperationNeedsOperator)
	if step := operationStep(record, recoverRegisterStep); step.Status == protocolstate.StepSucceeded || len(step.Output) != 0 {
		t.Fatalf("register step = %s with output %s, want it unresolved", step.Status, step.Output)
	}
}

// TestServerRecoverRegisterPollingIsBounded polls a backend that never
// becomes routable: each run inspects once, and the first run after the
// assertion expires asks for an operator.
func TestServerRecoverRegisterPollingIsBounded(t *testing.T) {
	f := newRegisterFixture(t, acceptedRegistration(), recoverInspectDeclaration())
	engine := f.runRegister(t)
	expires := f.registerTimes(t).assertionExpires
	polls := []struct {
		clock time.Time
		want  protocolstate.OperationStatus
	}{
		{expires.Add(-2 * time.Minute), protocolstate.OperationWaiting},
		{expires.Add(-time.Minute), protocolstate.OperationWaiting},
		{expires, protocolstate.OperationNeedsOperator},
	}
	for i, poll := range polls {
		f.inspectAt(t, poll.clock, poll.clock, "not_routable")
		f.requireRun(t, engine, poll.want)
		f.requireInspections(t, i+1)
	}
	if _, err := engine.Run(context.Background(), f.operation.OperationID); !errors.Is(err, ErrNeedsOperator) {
		t.Fatalf("run after suspension error = %v, want %v", err, ErrNeedsOperator)
	}
	f.requireInspections(t, len(polls))
}

// reopen closes the store and returns a new controller over the same file.
func (f *recoverFixture) reopen(t *testing.T) *Engine {
	t.Helper()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	f.openStore(t, f.path)
	engine := f.engine(t, f.store, f.newWorkflow(t, f.store))
	if _, err := engine.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	return engine
}

// TestServerRecoverRegisterSurvivesControllerRestart restarts the
// controller while the accepted registration waits to become routable.
func TestServerRecoverRegisterSurvivesControllerRestart(t *testing.T) {
	f := newRegisterFixture(t, acceptedRegistration(), recoverInspectDeclaration())
	f.runRegister(t)
	f.script(t, f.proxy, recoverTestInspect, backendReply("registered", "not_routable"), backendReply("registered", "routable"))
	f.requireRun(t, f.reopen(t), protocolstate.OperationWaiting)
	f.requireRun(t, f.reopen(t), protocolstate.OperationSucceeded)
	f.requireInspections(t, 2)
}

// TestServerRecoverRegisterCrashAfterDispatch kills the controller after
// the registration reached the proxy and before its result was recorded.
func TestServerRecoverRegisterCrashAfterDispatch(t *testing.T) {
	f := newRegisterFixture(t, acceptedRegistration(), recoverInspectDeclaration())
	operationID := f.accept(t).Record.OperationID
	crashed := &atomic.Bool{}
	f.recorders[recoverTestProxy].after = func(capability string) {
		if capability == recoverTestRegister {
			crashed.Store(true)
		}
	}
	first := f.engine(t, &crashAfterRestartStore{BoltStore: f.store, crashed: crashed}, f.workflow)
	if _, err := first.Run(context.Background(), operationID); !errors.Is(err, errSimulatedCrash) {
		t.Fatalf("crashed run error = %v, want the simulated crash", err)
	}
	f.script(t, f.proxy, recoverTestInspect, backendReply("registered", "routable"))
	f.requireRun(t, f.reopen(t), protocolstate.OperationSucceeded)
	f.requireInspections(t, 1)
}

// TestServerRecoverRegisterCancelledInspectionIsRepeated cancels the run
// during the inspection. The step keeps waiting and the next run repeats
// only the inspection.
func TestServerRecoverRegisterCancelledInspectionIsRepeated(t *testing.T) {
	f := newRegisterFixture(t, acceptedRegistration(), recoverInspectDeclaration())
	engine := f.runRegister(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.recorders[recoverTestProxy].after = func(string) { cancel() }
	f.script(t, f.proxy, recoverTestInspect, fakeadapter.Reply{Err: context.Canceled}, backendReply("registered", "routable"))
	if _, err := engine.Run(ctx, f.operation.OperationID); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled run error = %v, want %v", err, context.Canceled)
	}
	f.requireSettled(t, f.storedOperation(t), protocolstate.OperationWaiting)
	f.requireInspections(t, 1)
	f.requireRun(t, engine, protocolstate.OperationSucceeded)
	f.requireInspections(t, 2)
}

// TestServerRecoverRegisterReconcileRefusesUnboundStep calls Reconcile with
// steps that cannot be tied to a dispatched registration.
func TestServerRecoverRegisterReconcileRefusesUnboundStep(t *testing.T) {
	f := newRegisterFixture(t, acceptedRegistration(), recoverInspectDeclaration())
	f.runRegister(t)
	record := f.storedOperation(t)
	tests := map[string]func(*store.OperationStep){
		"another capability":  func(step *store.OperationStep) { step.CapabilityName = "integration.proxy.backend.drain" },
		"uncertain drain":     func(step *store.OperationStep) { step.StepID = recoverDrainStep },
		"uncertain save":      func(step *store.OperationStep) { step.StepID = recoverSaveStep },
		"no dispatch time":    func(step *store.OperationStep) { step.StartedAt = nil },
		"no recorded target":  func(step *store.OperationStep) { step.ResolvedInput = json.RawMessage(`{}`) },
		"unavailable adapter": func(step *store.OperationStep) { step.AdapterID = "integration.other" },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			f.script(t, f.proxy, recoverTestInspect, backendReply("registered", "routable"))
			step := operationStep(record, recoverRegisterStep)
			change(&step)
			resolution, err := f.workflow.Reconcile(context.Background(), record, step)
			if err != nil || resolution.State != ResolutionNeedsOperator || len(resolution.Output) != 0 {
				t.Fatalf("resolution = %#v, %v; want needs_operator", resolution, err)
			}
			f.requireInspections(t, 0)
		})
	}
}

func TestServerRecoverReconcileWithoutContext(t *testing.T) {
	f := newRegisterFixture(t, acceptedRegistration(), recoverInspectDeclaration())
	f.runRegister(t)
	var none context.Context
	record := f.storedOperation(t)
	resolution, err := f.workflow.Reconcile(none, record, operationStep(record, recoverRegisterStep))
	if err != nil || resolution.State != ResolutionNeedsOperator {
		t.Fatalf("resolution = %#v, %v; want needs_operator", resolution, err)
	}
	f.requireInspections(t, 0)
}
