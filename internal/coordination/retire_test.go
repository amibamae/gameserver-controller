package coordination

import (
	"slices"
	"testing"
	"time"
)

func TestRetirePreservesHeldWorkUntilReconciled(t *testing.T) {
	s, clock := newTestStore(t)
	mustApply(t, s, Claim("a1", "T1"))
	mustApply(t, s, Reserve("a1", "T1", []string{"x/owned.go"}))
	before := mustLoad(t, s)
	const refusal = "release, hand off, or reconcile task T1 before retiring agent \"a1\""
	wantApplyErr(t, s, MarkRetired("a1"), refusal)

	clock.advance(ClaimTTL)
	wantApplyErr(t, s, MarkRetired("a1"), refusal)
	after := mustLoad(t, s)
	wantEqual(t, "claim", after.Task("T1"), before.Task("T1"))
	wantEqual(t, "agent", after.Agent("a1"), before.Agent("a1"))
	wantEqual(t, "reservations", after.Files.CurrentOwners, before.Files.CurrentOwners)

	mustApply(t, s, Reconcile("operator"))
	retired := mustApply(t, s, MarkRetired("a1"))
	wantEqual(t, "retirement audit event", retired.Outcome.Events, []Event{{"a1", "retire", "a1", "one"}})
	wantEqual(t, "retired agent status", mustLoad(t, s).Agent("a1").Status, AgentRetired)
}

func TestRetirePreservesOtherOwnersAndDisablesAgent(t *testing.T) {
	s, clock := newTestStore(t)
	mustApply(t, s, Register(Registration{ID: "a1", Name: "one", SessionID: "session-one"}))
	mustApply(t, s, Claim("a2", "T1"))
	mustApply(t, s, Reserve("a2", "T1", []string{"x/other.go"}))
	before := mustLoad(t, s)
	mustApply(t, s, MarkRetired("a1"))
	after := mustLoad(t, s)
	wantEqual(t, "other claim", after.Task("T1"), before.Task("T1"))
	wantEqual(t, "another agent's reservations", after.Files.CurrentOwners, before.Files.CurrentOwners)
	wantEqual(t, "completed task history", after.Task("T3"), before.Task("T3"))
	wantEqual(t, "retirement timestamp", after.Agent("a1").RetiredAt, ts(0))

	const cannotAct = "agent \"a1\" is retired and cannot act"
	wantApplyErr(t, s, Claim("a1", "T2"), cannotAct)
	wantApplyErr(t, s, Handoff("a2", "T1", "a1", "review"), cannotAct)
	wantApplyErr(t, s, MarkRetired("a1"), cannotAct)
	for _, registration := range []Registration{
		{ID: "a1", Name: "new name"},
		{Name: "new name", SessionID: "session-one"},
		{ID: "another-id", Name: "new name", SessionID: "session-one"},
	} {
		wantApplyErr(t, s, Register(registration), "agent \"a1\" is retired and cannot re-register")
	}

	clock.advance(2 * ClaimTTL)
	mustApply(t, s, Reconcile("operator"))
	wantEqual(t, "retired status after reconcile", mustLoad(t, s).Agent("a1").Status, AgentRetired)
}

func TestRetireRequiresReconciliationOfOrphanReservations(t *testing.T) {
	s, _ := newTestStore(t)
	mustApply(t, s, func(st *State, now time.Time) (Outcome, error) {
		st.Files.CurrentOwners["x/orphan.go"] = Reservation{
			Agent: "a1", Task: "T1", ReservedAt: formatTime(now), ExpiresAt: formatTime(now.Add(ClaimTTL)),
		}
		return Outcome{Events: []Event{{"a1", "reserve", "T1", "fixture"}}}, nil
	})
	wantApplyErr(t, s, MarkRetired("a1"), "reconcile file reservations before retiring agent \"a1\"")
	mustApply(t, s, Reconcile("operator"))
	mustApply(t, s, MarkRetired("a1"))
	wantEqual(t, "retired agent status", mustLoad(t, s).Agent("a1").Status, AgentRetired)
}

func TestReconcileDoesNotReactivateRetiredAgentWithStaleOwnership(t *testing.T) {
	s, clock := newTestStore(t)
	mustApply(t, s, Claim("a1", "T1"))
	mustApply(t, s, func(st *State, _ time.Time) (Outcome, error) {
		st.Agent("a1").Status = AgentRetired
		return Outcome{Events: []Event{{"a1", "retire", "a1", "legacy fixture"}}}, nil
	})
	wantApplyErr(t, s, Handoff("a1", "T1", "a2", "review"), "agent \"a1\" is retired and cannot act")
	findings := Validate(mustLoad(t, s), clock.Now())
	want := Finding{Level: LevelError, Subject: "T1", Message: "task is held by retired agent a1"}
	if !slices.Contains(findings, want) {
		t.Fatalf("validation findings = %v, want %s", findings, want)
	}
	clock.advance(ClaimTTL)
	mustApply(t, s, Reconcile("operator"))
	state := mustLoad(t, s)
	wantEqual(t, "expired task", state.Task("T1").Status, StatusAvailable)
	wantEqual(t, "retired status", state.Agent("a1").Status, AgentRetired)
	wantEqual(t, "stale current task", state.Agent("a1").CurrentTask, (*string)(nil))
}

func TestHandoffRequiresRegisteredSource(t *testing.T) {
	s, _ := newTestStore(t)
	mustApply(t, s, Claim("a1", "T1"))
	mustApply(t, s, func(st *State, _ time.Time) (Outcome, error) {
		st.Agents.Agents = st.Agents.Agents[1:]
		return Outcome{Events: []Event{{"operator", "fixture", "a1", "missing agent"}}}, nil
	})
	wantApplyErr(t, s, Handoff("a1", "T1", "a2", "review"), "agent \"a1\" is not registered; run register first")
}

func TestClaimCannotRacePastRetirement(t *testing.T) {
	claimant, _ := newTestStore(t)
	operator := NewStore(claimant.Dir)
	operator.Now = claimant.Now
	claimant.beforeCommit = func() {
		mustApply(t, operator, MarkRetired("a1"))
	}
	_, err := claimant.Apply(AnyRevision, Claim("a1", "T1"))
	wantErr(t, err, "agent \"a1\" is retired and cannot act")
	state := mustLoad(t, claimant)
	wantEqual(t, "agent status", state.Agent("a1").Status, AgentRetired)
	wantEqual(t, "claim status", state.Task("T1").Status, StatusAvailable)
	wantEqual(t, "committed revisions", state.Revision(), int64(1))
}
