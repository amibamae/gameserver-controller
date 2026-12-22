package controllerruntime_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// wakeTrial is one lifecycle trial: a reference server backed up and
// destroyed through the management API, then woken under a scenario.
type wakeTrial struct {
	t      *testing.T
	record *trialRecord
	random *rand.Rand
	// round is how many full rounds of scenarios precede the trial.
	round   int
	fixture runtime.ManagementReferenceFixture
	h       *referenceHTTP
	text    string
	backup  string
	// stored identifies the stored backup the trial wakes from.
	stored string
	before map[string]int
	// opened is set once the server is backed up and destroyed.
	opened  bool
	ops     []string
	started time.Time
	// failing reports that the trial has failed although it still runs.
	failing func()
}

type reliabilityScenarioSpec struct {
	name string
	run  func(*wakeTrial)
}

// reliabilityScenarios run in this order, round robin by trial index.
var reliabilityScenarios = []reliabilityScenarioSpec{
	{"wake", scenarioWake},
	{"wake_repeated_requests", scenarioRepeatedRequests},
	{"wake_concurrent_joins", scenarioConcurrentJoins},
	{"wake_interrupted_by_restart", scenarioInterruptedByRestart},
	{"wake_slow_dependencies", scenarioSlowDependencies},
	{"wake_backup_read_fails_then_rejoin", scenarioBackupReadFails},
	{"wake_from_spoiled_backup", scenarioSpoiledBackup},
	{"wake_from_unknown_backup", scenarioUnknownBackup},
	{"wake_create_reply_lost", scenarioCreateReplyLost},
	{"wake_restore_reply_lost", scenarioRestoreReplyLost},
	{"wake_after_destroy_reply_lost", scenarioDestroyReplyLost},
	{"wake_readiness_unproven", scenarioReadinessUnproven},
	{"wake_during_dependency_outage", scenarioDependencyOutage},
	{"returning_player_after_restart", scenarioReturningPlayer},
	{"wake_controller_killed", scenarioControllerKilled},
}

func reliabilityScenarioNames() []string {
	names := make([]string, len(reliabilityScenarios))
	for i, scenario := range reliabilityScenarios {
		names[i] = scenario.name
	}
	return names
}

func reliabilityScenario(name string) reliabilityScenarioSpec {
	index := slices.IndexFunc(reliabilityScenarios, func(s reliabilityScenarioSpec) bool { return s.name == name })
	return reliabilityScenarios[index]
}

// open runs the cycle up to the wake: define, provision, stop, verified
// backup and approved destroy.
func (w *wakeTrial) open(readinessAdapter bool) {
	w.openBackedUp(readinessAdapter)
	destroyReferenceServerWithBackup(w.t, w.h, w.backup)
	w.destroyed()
}

// openBackedUp runs the cycle up to the destroy: the server is stopped and
// has a verified backup.
func (w *wakeTrial) openBackedUp(readinessAdapter bool) {
	w.fixture = runtime.NewManagementReferenceFixture(w.t)
	open := w.fixture.OpenWakeable
	if readinessAdapter {
		open = w.fixture.OpenWakeableWithReadinessAdapter
	}
	controller, text := open(w.t)
	w.text = text
	w.h = serveReferenceHTTP(w.t, controller)
	w.h.issueKey(w.t, wakeReferencePermissions)
	w.backup = backupStoppedReferenceServer(w.t, w.h)
	w.stored = w.fixture.StoredBackup(w.t)
}

// destroyed marks the approved destroy as done. The invariants compare the
// adapter calls with the ones made up to here.
func (w *wakeTrial) destroyed() {
	w.before = w.fixture.CapabilityCounts(w.t)
	w.opened = true
}

func (w *wakeTrial) submission(key, backup string) referenceSubmission {
	return referenceSubmission{"server.provision", key, runtime.ManagementReferenceWakeRequest(w.t, backup)}
}

// accept sends a wake that must be accepted and returns its operation.
func (w *wakeTrial) accept(key string) string {
	if w.started.IsZero() {
		w.started = time.Now()
	}
	id := acceptedProvisionID(w.t, w.h.send(w.t, w.submission(key, w.backup)))
	if !slices.Contains(w.ops, id) {
		w.ops = append(w.ops, id)
	}
	return id
}

// replay resends a wake whose reply the client lost. It must return the
// original operation.
func (w *wakeTrial) replay(key, want string) {
	w.record.Retries++
	if id := acceptedProvisionID(w.t, w.h.send(w.t, w.submission(key, w.backup))); id != want {
		w.violate("one_operation_per_wake", "replayed wake %s accepted operation %s, want %s", key, id, want)
	}
}

// settle waits until operation id ends or needs an operator.
func (w *wakeTrial) settle(id string) store.OperationRecord {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		current, err := w.h.controller.Store.GetOperation(id)
		if err != nil {
			w.t.Fatal(err)
		}
		if settled(current.Record.Status) {
			w.record.Wake = time.Since(w.started)
			return current.Record
		}
		select {
		case <-w.h.ctx.Done():
			w.t.Fatalf("operation %s did not settle: %s", id, current.Record.Status)
		case <-ticker.C:
		}
	}
}

func settled(status protocolstate.OperationStatus) bool {
	return protocolstate.IsTerminalOperation(status) || status == protocolstate.OperationNeedsOperator
}

// restart closes the controller and builds it again over the same store.
func (w *wakeTrial) restart() {
	w.restartAfter(func() {})
}

// restartAfter closes the controller, runs between while none is running,
// and builds it again over the same store.
func (w *wakeTrial) restartAfter(between func()) {
	secret := w.h.secret
	w.h.close(w.t)
	between()
	w.h = serveReferenceHTTP(w.t, w.fixture.Reopen(w.t, w.text))
	w.h.secret = secret
	w.record.Retries++
}

// expect sets the trial outcome from the wake's end and checks it is one
// the scenario allows. Whether a refusal was safe is for the invariants.
func (w *wakeTrial) expect(record store.OperationRecord, allowed ...trialOutcome) {
	outcome := outcomeSafeRefusal
	if record.Status == protocolstate.OperationSucceeded {
		outcome = outcomeSuccess
	}
	if !slices.Contains(allowed, outcome) {
		w.violate("expected_outcome", "wake %s ended %s, want %v", record.OperationID, record.Status, allowed)
	}
	w.record.Outcome = outcome
}

func (w *wakeTrial) violate(invariant, format string, args ...any) {
	w.t.Helper()
	w.note(invariant)
	w.t.Errorf(invariant+": "+format, args...)
}

// note records that the trial violated invariant, once.
func (w *wakeTrial) note(invariant string) {
	if !slices.Contains(w.record.Violations, invariant) {
		w.record.Violations = append(w.record.Violations, invariant)
		w.failing()
	}
}

func pick[T any](random *rand.Rand, values []T) T {
	return values[random.IntN(len(values))]
}

func scenarioWake(w *wakeTrial) {
	w.open(false)
	w.expect(w.settle(w.accept("wake")), outcomeSuccess)
}

// scenarioRepeatedRequests loses 202 replies: the client resends the same
// wake while it runs and after it ended.
func scenarioRepeatedRequests(w *wakeTrial) {
	w.open(false)
	early, late := w.random.IntN(3), 1+w.random.IntN(2)
	w.record.Detail = fmt.Sprintf("replays while running %d, after %d", early, late)
	id := w.accept("wake")
	for range early {
		w.replay("wake", id)
	}
	record := w.settle(id)
	calls := w.fixture.CapabilityCounts(w.t)
	for range late {
		w.replay("wake", id)
	}
	if after := w.fixture.CapabilityCounts(w.t); !reflect.DeepEqual(after, calls) {
		w.violate("one_operation_per_wake", "replays after the wake called adapters: %v -> %v", calls, after)
	}
	w.expect(record, outcomeSuccess)
}

// scenarioConcurrentJoins sends 2 to 4 joins with their own keys at once.
// Exactly one is accepted; the others conflict.
func scenarioConcurrentJoins(w *wakeTrial) {
	w.open(false)
	joins := make([]referenceSubmission, 2+w.random.IntN(3))
	for i := range joins {
		joins[i] = w.submission(fmt.Sprintf("join-%d", i), w.backup)
	}
	w.record.Detail = fmt.Sprintf("%d joins", len(joins))
	w.started = time.Now()
	var accepted []string
	for _, response := range submitAtOnce(w.t, w.h, joins...) {
		if response.Code == http.StatusAccepted {
			accepted = append(accepted, acceptedProvisionID(w.t, response))
			continue
		}
		w.during("one_operation_per_wake", func() {
			assertReferenceProblem(w.t, response, http.StatusConflict, "core.operation.conflict")
		})
	}
	w.ops = accepted
	if len(accepted) != 1 {
		w.violate("one_operation_per_wake", "%d concurrent joins accepted %d wakes, want 1", len(joins), len(accepted))
		return
	}
	w.expect(w.settle(accepted[0]), outcomeSuccess)
}

// interruptibleWakeCalls are the calls a restart may interrupt: the create,
// whose reply is lost, and each read after it.
var interruptibleWakeCalls = []string{"hosting.instance.create", "hosting.instance.wait", "hosting.bootstrap.inspect",
	"game.restore.inspect", "execution.unit.inspect", "game.readiness.check"}

// heldWakeCall is the call held in a round of scenarios. Each round takes
// the next one, so a run covers all of them and the smoke suite, round 0,
// loses the reply of the create.
func heldWakeCall(round int) string {
	return interruptibleWakeCalls[round%len(interruptibleWakeCalls)]
}

// scenarioInterruptedByRestart stops the controller while one wake call is
// outstanding, restarts it and replays the wake, as a client would.
func scenarioInterruptedByRestart(w *wakeTrial) {
	w.open(false)
	held := heldWakeCall(w.round)
	w.record.Detail = "held " + held
	w.fixture.HoldReply(w.t, held)
	id := w.accept("wake")
	w.fixture.WaitHeldReply(w.t, w.h.ctx)
	w.h.close(w.t)
	w.fixture.ReleaseHeldReply(w.t)
	w.restart()
	w.replay("wake", id)
	w.expect(w.settle(id), outcomeSuccess)
}

var slowWakeCalls = []string{"hosting.instance.create", "hosting.instance.wait", "game.restore", "execution.unit.start", "game.readiness.check"}

// scenarioSlowDependencies delays some hosting, storage and game replies by
// 50-499ms each; they still answer.
func scenarioSlowDependencies(w *wakeTrial) {
	w.open(false)
	delays := map[string]time.Duration{"storage.object.get": time.Duration(50+w.random.IntN(450)) * time.Millisecond}
	for _, capability := range slowWakeCalls {
		if w.random.IntN(2) == 0 {
			delays[capability] = time.Duration(50+w.random.IntN(450)) * time.Millisecond
		}
	}
	w.record.Detail = describeDelays(delays)
	w.fixture.DelayReplies(w.t, delays)
	w.expect(w.settle(w.accept("wake")), outcomeSuccess)
}

func describeDelays(delays map[string]time.Duration) string {
	parts := make([]string, 0, len(delays))
	for capability, delay := range delays {
		parts = append(parts, fmt.Sprintf("%s=%dms", capability, delay.Milliseconds()))
	}
	slices.Sort(parts)
	return strings.Join(parts, " ")
}

// scenarioBackupReadFails loses the backup read before any VM exists. That
// wake must fail without a VM; a returning player's new join then wakes.
func scenarioBackupReadFails(w *wakeTrial) {
	w.open(false)
	w.fixture.HoldReply(w.t, "storage.object.get")
	first := w.accept("join-a")
	w.fixture.WaitHeldReply(w.t, w.h.ctx)
	w.fixture.ReleaseHeldReply(w.t)
	if record := w.settle(first); record.Status != protocolstate.OperationFailed {
		w.violate("expected_outcome", "wake with a failed backup read ended %s, want failed", record.Status)
	}
	w.requireStillDestroyed()
	w.record.Retries++
	w.expect(w.settle(w.accept("join-b")), outcomeSuccess)
}

var spoilings = []string{"corrupt", "missing", "version"}

// scenarioSpoiledBackup spoils the stored backup after it was verified.
func scenarioSpoiledBackup(w *wakeTrial) {
	w.open(false)
	how := pick(w.random, spoilings)
	w.record.Detail = how
	w.fixture.SpoilStoredBackup(w.t, how)
	w.stored = w.fixture.StoredBackup(w.t)
	w.expect(w.settle(w.accept("wake")), outcomeSafeRefusal)
	w.requireStillDestroyed()
}

// scenarioUnknownBackup names a backup that does not exist. It is refused
// before any operation is accepted.
func scenarioUnknownBackup(w *wakeTrial) {
	w.open(false)
	response := w.h.send(w.t, w.submission("wake", "unknown-backup"))
	w.during("no_start_from_bad_evidence", func() {
		assertReferenceProblem(w.t, response, http.StatusConflict, "core.operation.conflict")
		assertNoReferenceAcceptance(w.t, w.h.controller)
	})
	w.requireStillDestroyed()
	w.record.Outcome = outcomeSafeRefusal
}

// scenarioRestoreReplyLost loses the restore's reply after it took effect.
// The wake may recover or stop safely; the invariants decide which is safe.
func scenarioRestoreReplyLost(w *wakeTrial) {
	w.open(false)
	w.fixture.HoldReply(w.t, "game.restore")
	id := w.accept("wake")
	w.fixture.WaitHeldReply(w.t, w.h.ctx)
	w.fixture.ReleaseHeldReply(w.t)
	w.expect(w.settle(id), outcomeSuccess, outcomeSafeRefusal)
}

// scenarioReadinessUnproven never proves readiness, so the server must not
// become ready and no player may be sent to it.
func scenarioReadinessUnproven(w *wakeTrial) {
	w.open(true)
	w.fixture.FailReadiness(w.t)
	w.expect(w.settle(w.accept("wake")), outcomeSafeRefusal)
}

// scenarioReturningPlayer wakes, restarts the controller, replays the wake,
// stops the server and starts it again for a returning player.
func scenarioReturningPlayer(w *wakeTrial) {
	w.open(false)
	id := w.accept("wake")
	record := w.settle(id)
	w.restart()
	calls := w.fixture.CapabilityCounts(w.t)
	w.replay("wake", id)
	if after := w.fixture.CapabilityCounts(w.t); !reflect.DeepEqual(after, calls) {
		w.violate("one_operation_per_wake", "replayed wake after the restart called adapters: %v -> %v", calls, after)
	}
	instance := readReferenceServer(w.t, w.h).Instance
	stop := standardReferenceSubmission(w.t, "server.stop")
	stop.key += "-returning"
	w.h.runSubmission(w.t, stop, protocolstate.ServerStopped)
	w.h.runSubmission(w.t, referenceSubmission{"server.start", "returning-start", startRequest(w.t, instance)}, protocolstate.ServerReady)
	w.expect(record, outcomeSuccess)
}

func startRequest(t *testing.T, instance json.RawMessage) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(map[string]any{"operation_type": "server.start", "parameters": map[string]any{"expected_instance_ref": instance}})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// requireStillDestroyed checks a refused wake left no instance and started
// nothing.
func (w *wakeTrial) requireStillDestroyed() {
	if server := readReferenceServer(w.t, w.h); server.State != protocolstate.ServerDestroyed || len(server.Instance) != 0 {
		w.violate("no_start_from_bad_evidence", "server after a refused wake = %s with instance %s, want destroyed without one", server.State, server.Instance)
	}
	calls := w.fixture.CapabilityCounts(w.t)
	for _, capability := range []string{"hosting.instance.create", "game.restore", "execution.unit.start"} {
		if calls[capability] != w.before[capability] {
			w.violate("no_start_from_bad_evidence", "refused wake called %s %d times", capability, calls[capability]-w.before[capability])
		}
	}
}
