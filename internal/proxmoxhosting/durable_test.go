package proxmoxhosting

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	otherStart   = "UPID:pve01:00001A2F:0012D689:5F8A1B2E:qmstart:101:gsc@pve!controller:"
	siblingStart = "UPID:pve01:00001A30:0012D690:5F8A1B2F:qmstart:101:gsc@pve!other:"
	humanStart   = "UPID:pve01:00001A31:0012D691:5F8A1B30:qmstart:101:mae@pam:"
	otherBinding = "an unresolved power request was saved for another adapter, environment, endpoint or name of this Proxmox guest; no request was sent"
)

var forbidden = reply{http.StatusForbidden, ""}

// powerCase is a start or a stop as the scripted Proxmox host sees it.
type powerCase struct {
	capability, action, send, task, upid string
	before, after                        reply
	from, to                             string
}

var powerCases = map[string]powerCase{
	"start": {capabilityStart, "start", startPath, startTask, startUPID, stopped, running, stateStopped, stateActive},
	"stop":  {capabilityStop, "stop", stopPath, stopTask, stopUPID, running, stopped, stateActive, stateStopped},
}

// interruptions end the first controller process at each point after the
// request was saved. sent is how many requests reached Proxmox.
var interruptions = map[string]struct {
	sent      int
	interrupt func(*fixture, powerCase)
}{
	"saved but not sent": {0, func(f *fixture, _ powerCase) {
		f.adapter.credentials = &lendsOnce{limit: 2}
		f.faults.settle = errors.New("process ended")
	}},
	"sent and the reply lost": {1, func(f *fixture, c powerCase) { f.proxmox.set(c.send, lost) }},
	"sent and the task ID not saved": {1, func(f *fixture, _ powerCase) {
		f.faults.record = errors.New("process ended")
	}},
	"sent and the task ID saved": {1, func(*fixture, powerCase) {}},
}

// lendsOnce lends the token limit times and then fails.
type lendsOnce struct{ limit, uses int }

func (c *lendsOnce) WithCredential(reference string, use func([]byte) error) error {
	if c.uses++; c.uses > c.limit {
		return errors.New("no credential")
	}
	return testCredentials{}.WithCredential(reference, use)
}

// interrupted runs the action, ends the process at the given point, and
// starts a new one on the same database.
func interrupted(t *testing.T, c powerCase, interrupt func(*fixture, powerCase)) *fixture {
	t.Helper()
	f := newFixture(t, testCredentials{}, map[string][]reply{
		statusPath: {c.before}, c.send: {ok(`{"data":"` + c.upid + `"}`)}, c.task: {taskReply(c.upid, "101", "running", "")},
	})
	f.adapter.config.TaskWait, f.adapter.config.PollInterval = 50*time.Millisecond, time.Second
	interrupt(f, c)
	_, _ = f.invoke(c.capability) // Each interruption has its own answer; the restart is under test.
	f.restart(t)
	f.adapter.config.TaskWait, f.adapter.config.PollInterval = 50*time.Millisecond, time.Second
	return f
}

func (f *fixture) sent(route string) int {
	sent := 0
	for _, call := range f.proxmox.takeCalls() {
		if call == route {
			sent++
		}
	}
	return sent
}

func (f *fixture) outcome(t *testing.T, capability string) adapter.Outcome {
	t.Helper()
	response, err := f.invoke(capability)
	if err != nil {
		t.Fatal(err)
	}
	return response.Result.Outcome
}

// TestRestartFollowsTheRequestInsteadOfRepeatingIt ends the controller at each
// point after the request was saved. The new process finds the task, follows
// it, and never sends the request again.
func TestRestartFollowsTheRequestInsteadOfRepeatingIt(t *testing.T) {
	for name, c := range powerCases {
		for point, stage := range interruptions {
			if stage.sent == 0 {
				continue
			}
			t.Run(name+"/"+point, func(t *testing.T) {
				f := interrupted(t, c, stage.interrupt)
				if sent := f.sent(c.send); sent != stage.sent {
					t.Fatalf("requests before the restart = %d, want %d", sent, stage.sent)
				}
				f.proxmox.set(tasksPath, taskListReply(listed(c.upid, true)))
				if got := f.outcome(t, c.capability); got != adapter.OutcomeAccepted {
					t.Fatalf("outcome while the task runs = %s, want accepted", got)
				}
				f.now = f.now.Add(1000 * unresolvedHold)
				if got := f.outcome(t, c.capability); got != adapter.OutcomeAccepted {
					t.Fatalf("outcome much later = %s, want accepted", got)
				}
				f.proxmox.set(c.task, finished(c.upid))
				f.proxmox.set(statusPath, c.after)
				f.restart(t)
				if got := f.outcome(t, c.capability); got != adapter.OutcomeCompleted {
					t.Fatalf("outcome after the task ended = %s, want completed", got)
				}
				if sent := f.sent(c.send); sent != 0 {
					t.Fatalf("requests after the restart = %d, want none", sent)
				}
				f.checkSaved(t, store.InstancePowerSettled, settledReached, c.upid)
			})
		}
	}
}

func (f *fixture) checkSaved(t *testing.T, state store.InstancePowerState, reason, taskID string) {
	t.Helper()
	saved, err := f.store.GetInstancePower(powerProvider, "pve01/101")
	if err != nil {
		t.Fatal(err)
	}
	if saved.State != state || saved.SettledReason != reason || saved.TaskID != taskID {
		t.Fatalf("saved request = %s %q task %q, want %s %q task %q", saved.State, saved.SettledReason, saved.TaskID, state, reason, taskID)
	}
	if saved.OperationID != "operation-1" || saved.StepID != "step-1" || saved.Requester != "gsc@pve!controller" {
		t.Fatalf("saved request is bound to %q %q %q", saved.OperationID, saved.StepID, saved.Requester)
	}
}

// TestTimeAloneNeverReleasesARequest: while Proxmox does not answer about the
// task, neither time nor another restart allows a second request.
func TestTimeAloneNeverReleasesARequest(t *testing.T) {
	for name, c := range powerCases {
		for point, stage := range interruptions {
			t.Run(name+"/"+point, func(t *testing.T) {
				checkNeverReleased(t, interrupted(t, c, stage.interrupt), c)
			})
		}
	}
}

func checkNeverReleased(t *testing.T, f *fixture, c powerCase) {
	t.Helper()
	f.proxmox.takeCalls()
	f.proxmox.set(tasksPath, forbidden)
	f.proxmox.set(c.task, forbidden)
	for range 3 {
		f.now = f.now.Add(1000 * unresolvedHold)
		if got := f.outcome(t, c.capability); got != adapter.OutcomeUnknown {
			t.Fatalf("outcome = %s, want outcome_unknown", got)
		}
		f.restart(t)
	}
	if sent := f.sent(c.send); sent != 0 {
		t.Fatalf("requests = %d, want none", sent)
	}
}

// TestRequestThatNeverArrivedIsSentAfterTheHold: Proxmox's task list shows no
// task for the hold, seen by one process. A restart starts the hold again.
func TestRequestThatNeverArrivedIsSentAfterTheHold(t *testing.T) {
	for name, c := range powerCases {
		t.Run(name, func(t *testing.T) {
			f := interrupted(t, c, interruptions["saved but not sent"].interrupt)
			step := func(wait time.Duration, sent int) {
				t.Helper()
				f.now = f.now.Add(wait)
				f.outcome(t, c.capability)
				if got := f.sent(c.send); got != sent {
					t.Fatalf("requests = %d, want %d", got, sent)
				}
			}
			step(0, 0)
			step(unresolvedHold-time.Second, 0)
			f.restart(t)
			f.adapter.config.TaskWait, f.adapter.config.PollInterval = 50*time.Millisecond, time.Second
			step(time.Hour, 0)
			step(unresolvedHold-time.Second, 0)
			step(time.Second, 1)
			saved, err := f.store.GetInstancePower(powerProvider, "pve01/101")
			if err != nil || saved.Generation != 2 {
				t.Fatalf("generation = %d, %v, want 2", saved.Generation, err)
			}
		})
	}
}

// TestLostTaskMustBeUnmistakable: a task is adopted only if it is the one new
// task of the same token, and called missing only if the token could see it.
func TestLostTaskMustBeUnmistakable(t *testing.T) {
	tests := map[string]struct {
		before, after []string
		token         string
		upid          string
		released      bool
	}{
		"the new task":                 {nil, []string{startUPID}, "", startUPID, true},
		"an old task beside it":        {[]string{otherStart}, []string{startUPID, otherStart}, "", startUPID, true},
		"only an old task":             {[]string{otherStart}, []string{otherStart}, "", "", true},
		"someone else's task":          {nil, []string{humanStart}, "", "", true},
		"two new tasks":                {nil, []string{startUPID, otherStart}, "", "", false},
		"another token of the account": {nil, []string{siblingStart}, "", "", false},
		"a changed token":              {nil, nil, "gsc@pve!rotated=00000000-0000-0000-0000-000000000000", "", false},
	}
	entries := func(upids []string) reply {
		var list []string
		for _, upid := range upids {
			list = append(list, listed(upid, false))
		}
		return taskListReply(list...)
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, testCredentials{}, map[string][]reply{
				statusPath: {stopped}, startPath: {lost}, startTask: {finished(startUPID)}, tasksPath: {entries(tt.before)},
			})
			f.outcome(t, capabilityStart)
			f.proxmox.set(tasksPath, entries(tt.after))
			f.adapter.credentials = testCredentials{token: tt.token}
			for range 2 {
				if _, err := f.invoke(capabilityInspect); err != nil {
					t.Fatal(err)
				}
				f.now = f.now.Add(unresolvedHold)
			}
			state, reason := store.InstancePowerPending, ""
			if tt.released {
				state, reason = store.InstancePowerSettled, settledNeverSeen
			}
			if tt.upid != "" {
				reason = settledTaskEnded
			}
			f.checkSaved(t, state, reason, tt.upid)
		})
	}
}

// TestUnreadableTaskIsLookedUpInTheList: a task whose status cannot be read
// is over only if the list no longer holds it and the token could see it.
func TestUnreadableTaskIsLookedUpInTheList(t *testing.T) {
	tests := map[string]struct {
		list  reply
		token string
		state store.InstancePowerState
	}{
		"not listed":           {taskListReply(), "", store.InstancePowerSettled},
		"listed as running":    {taskListReply(listed(startUPID, true)), "", store.InstancePowerPending},
		"unreadable list":      {forbidden, "", store.InstancePowerPending},
		"list for other token": {taskListReply(), "gsc@pve!rotated=00000000-0000-0000-0000-000000000000", store.InstancePowerPending},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {startSent}, startTask: {forbidden}})
			f.proxmox.set(tasksPath, taskListReply(), tt.list)
			f.outcome(t, capabilityStart)
			f.adapter.credentials = testCredentials{token: tt.token}
			for range 2 {
				f.now = f.now.Add(unresolvedHold)
				if _, err := f.invoke(capabilityInspect); err != nil {
					t.Fatal(err)
				}
			}
			saved, err := f.store.GetInstancePower(powerProvider, "pve01/101")
			if err != nil || saved.State != tt.state || saved.TaskID != startUPID {
				t.Fatalf("saved request = %s task %q, %v, want %s", saved.State, saved.TaskID, err, tt.state)
			}
		})
	}
}

// TestRequestThatTookEffectIsNotHeld: the guest was seen running while its
// start task still ran, and stopped again before the task ended.
func TestRequestThatTookEffectIsNotHeld(t *testing.T) {
	runs := taskReply(startUPID, "101", "running", "")
	f := newFixture(t, testCredentials{}, map[string][]reply{
		statusPath: {stopped, running, stopped}, startPath: {startSent}, startTask: {runs},
	})
	f.adapter.config.TaskWait, f.adapter.config.PollInterval = 50*time.Millisecond, time.Second
	if got := f.outcome(t, capabilityStart); got != adapter.OutcomeCompleted {
		t.Fatalf("outcome = %s, want completed", got)
	}
	f.proxmox.takeCalls()
	f.checkPendingInspect(t, "task still runs", wantPower{state: "stopped", upid: startUPID, diagnostic: unresolvedStart, calls: []string{startTask, statusPath}})
	f.proxmox.set(startTask, finished(startUPID))
	f.checkPendingInspect(t, "task ended", wantPower{state: "stopped", calls: []string{startTask, statusPath}})
	f.checkSaved(t, store.InstancePowerSettled, settledReached, startUPID)
}

// TestNothingIsSentWithoutAFullRecord covers what must be known and saved
// before the request.
func TestNothingIsSentWithoutAFullRecord(t *testing.T) {
	const (
		unlisted = "the Proxmox guest's tasks could not be listed; no request was sent"
		busy     = "another start task of this Proxmox guest is still running; no request was sent"
		unsaved  = "the start request could not be saved; no request was sent"
		changed  = "the Proxmox API token is unavailable or has changed; no request was sent"
	)
	tests := map[string]struct {
		list    reply
		prepare func(*fixture)
		message string
	}{
		"unreadable task list":         {forbidden, func(*fixture) {}, unlisted},
		"task of another guest listed": {taskListReply(listed("UPID:pve01:00001A2B:0012D687:5F8A1B2C:qmstart:102:gsc@pve!controller:", false)), func(*fixture) {}, unlisted},
		"malformed token":              {taskListReply(), func(f *fixture) { f.adapter.credentials = &tokens{testToken, "bad"} }, unlisted},
		"running task without record":  {taskListReply(listed(humanStart, true)), func(*fixture) {}, busy},
		"store refuses the write":      {taskListReply(), func(f *fixture) { f.faults.begin = errors.New("disk full") }, unsaved},
		"token changes in between": {taskListReply(), func(f *fixture) {
			f.adapter.credentials = &tokens{testToken, testToken, "gsc@pve!rotated=00000000-0000-0000-0000-000000000000"}
		}, changed},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, tasksPath: {tt.list}, startPath: {startSent}})
			tt.prepare(f)
			if _, err := f.invoke(capabilityStart); err == nil || err.Error() != tt.message {
				t.Fatalf("error = %v, want %q", err, tt.message)
			}
			if f.sent(startPath) != 0 {
				t.Fatal("a request was sent")
			}
			saved, err := f.store.GetInstancePower(powerProvider, "pve01/101")
			if err == nil && saved.State == store.InstancePowerPending {
				t.Fatal("a request that was never sent stayed pending")
			}
		})
	}
}

// tokens lends each token once, in order.
type tokens []string

func (c *tokens) WithCredential(reference string, use func([]byte) error) error {
	token := (*c)[0]
	*c = (*c)[1:]
	return testCredentials{token: token}.WithCredential(reference, use)
}

// TestSaveFailureAfterTheRequest: an answer that could not be saved leaves the
// request pending, and the next call recovers it from Proxmox.
func TestSaveFailureAfterTheRequest(t *testing.T) {
	full := errors.New("disk full")
	t.Run("task ID", func(t *testing.T) {
		f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped, running}, startPath: {startSent}, startTask: {finished(startUPID)}})
		f.faults.record = full
		f.checkPower(t, "start", capabilityStart, wantPower{outcome: "outcome_unknown", state: "unknown", upid: startUPID,
			diagnostic: "the start request was sent, but its task ID could not be saved", calls: []string{statusPath, tasksPath, startPath}})
		f.proxmox.set(tasksPath, taskListReply(listed(startUPID, false)))
		f.proxmox.set(statusPath, stopped)
		f.checkPower(t, "still not saved", capabilityStart, wantPower{outcome: "outcome_unknown", state: "unknown", diagnostic: unresolvedStart, calls: []string{tasksPath, statusPath}})
		f.faults.record = nil
		f.proxmox.set(statusPath, running)
		f.checkPower(t, "retry", capabilityStart, wantPower{outcome: "completed", state: "active", upid: startUPID, calls: []string{tasksPath, startTask, statusPath}})
	})
	t.Run("rejection", func(t *testing.T) {
		f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {forbidden}})
		f.faults.settle = full
		f.checkError(t, "start", capabilityStart, "Proxmox did not accept the start request, but that could not be saved", statusPath, tasksPath, startPath)
		f.checkSaved(t, store.InstancePowerPending, "", "")
	})
	t.Run("settlement", func(t *testing.T) {
		f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {startSent}, startTask: {finished(startUPID)}})
		f.outcome(t, capabilityStart)
		f.proxmox.takeCalls()
		f.now = f.now.Add(unresolvedHold)
		f.faults.settle = full
		f.checkPower(t, "retry", capabilityStart, wantPower{outcome: "outcome_unknown", state: "unknown", upid: startUPID,
			diagnostic: "the start request is over, but that could not be saved", calls: []string{startTask, statusPath}})
	})
}

// TestSavedRequestOfAnotherBindingIsRefused: a changed configuration cannot
// hide, adopt or release a request made under the old one.
func TestSavedRequestOfAnotherBindingIsRefused(t *testing.T) {
	changes := map[string]func(*store.InstancePowerIntent){
		"adapter":     func(i *store.InstancePowerIntent) { i.AdapterID = "hosting.proxmox-old" },
		"environment": func(i *store.InstancePowerIntent) { i.EnvironmentID = "production" },
		"endpoint":    func(i *store.InstancePowerIntent) { i.Endpoint = "other-host:8006" },
		"guest name":  func(i *store.InstancePowerIntent) { i.InstanceName = "paper-old" },
		"action":      func(i *store.InstancePowerIntent) { i.Action = "reboot" },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {startSent}})
			intent := store.InstancePowerIntent{InstancePowerBinding: f.adapter.binding(), Action: "start",
				OperationID: "operation-0", StepID: "step-0", Requester: "gsc@pve!controller"}
			change(&intent)
			if _, err := f.store.BeginInstancePower(intent, 0); err != nil {
				t.Fatal(err)
			}
			f.restart(t)
			for _, capability := range []string{capabilityInspect, capabilityStart, capabilityStop} {
				f.checkError(t, capability, capability, otherBinding)
			}
		})
	}
}

func TestUnreadableRecordIsRefused(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {lost}})
	f.outcome(t, capabilityStart)
	f.proxmox.takeCalls()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	corrupt(t, f.path)
	f.start(t)
	f.checkError(t, "start", capabilityStart, "the saved power request of this Proxmox guest could not be read; no request was sent")
}

func corrupt(t *testing.T, path string) {
	t.Helper()
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte("instance_power_requests"))
		key, _ := bucket.Cursor().First()
		return bucket.Put(slices.Clone(key), []byte(`{"state":"settled"}`))
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestAdapterNeedsADurableStore(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{})
	const message = "Proxmox hosting adapter needs a durable store for its power requests"
	if _, err := New(testConfig(), "1.0.0", testCredentials{}, f.adapter.client, nil); err == nil || err.Error() != message {
		t.Fatalf("error = %v, want %q", err, message)
	}
}

// TestRequestIsSavedBeforeItIsSent reads the database when Proxmox receives
// the request, and again when the adapter reads the task.
func TestRequestIsSavedBeforeItIsSent(t *testing.T) {
	for name, c := range powerCases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, testCredentials{}, map[string][]reply{
				statusPath: {c.before, c.after}, c.send: {ok(`{"data":"` + c.upid + `"}`)}, c.task: {finished(c.upid)},
			})
			saved := map[string]store.InstancePowerRecord{}
			f.proxmox.onRequest = func(route string) {
				if record, err := f.store.GetInstancePower(powerProvider, "pve01/101"); err == nil {
					saved[route] = record
				}
			}
			f.outcome(t, c.capability)
			request, task := saved[c.send], saved[c.task]
			if request.State != store.InstancePowerPending || request.Action != c.action || request.InstancePowerBinding != f.adapter.binding() {
				t.Fatalf("saved when the request arrived = %+v", request)
			}
			if request.TaskID != "" || task.TaskID != c.upid || task.Generation != request.Generation {
				t.Fatalf("saved task = %q then %q", request.TaskID, task.TaskID)
			}
		})
	}
}

// TestHoldOfAnEarlierRequestDoesNotCount: a save that fails after reaching
// the disk leaves a new pending request, which needs a hold of its own.
func TestHoldOfAnEarlierRequestDoesNotCount(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {stopped}, startPath: {lost}})
	f.outcome(t, capabilityStart)
	f.outcome(t, capabilityStart) // The first look starts the hold.
	f.now = f.now.Add(unresolvedHold)
	f.faults.beginSaved = errors.New("disk full")
	f.proxmox.takeCalls()
	f.checkError(t, "start after the hold", capabilityStart, "the start request could not be saved; no request was sent",
		tasksPath, statusPath, statusPath, tasksPath)
	f.faults.beginSaved = nil
	f.outcome(t, capabilityStart)
	if sent := f.sent(startPath); sent != 0 {
		t.Fatalf("requests = %d, want none before a new hold", sent)
	}
}
