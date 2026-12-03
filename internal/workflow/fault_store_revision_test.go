package workflow

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// claimRaceWait bounds how long one controller's claim waits for the other.
// A timeout lets the write go ahead, so a broken setup fails the test's
// assertions instead of hanging it.
const claimRaceWait = 5 * time.Second

// claimRace interleaves two controllers' step claims so that both claims are
// computed from the same stored revision: the first claim is written, the
// second is written while the first controller still waits to dispatch, and
// only then do both claims return to their engines.
type claimRace struct {
	mu            sync.Mutex
	arrivals      int
	secondArrived chan struct{}
	firstWritten  chan struct{}
	secondWritten chan struct{}
}

func newClaimRace() *claimRace {
	return &claimRace{secondArrived: make(chan struct{}), firstWritten: make(chan struct{}), secondWritten: make(chan struct{})}
}

// arrive returns this claimant's position: 0 for the first, 1 for the second.
func (r *claimRace) arrive() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	position := r.arrivals
	r.arrivals++
	return position
}

// write runs one claim write at its place in the race.
func (r *claimRace) write(claim func() (store.StoredOperation, error)) (store.StoredOperation, error) {
	switch r.arrive() {
	case 0:
		waitClaimRace(r.secondArrived)
		updated, err := claim()
		close(r.firstWritten)
		waitClaimRace(r.secondWritten)
		return updated, err
	case 1:
		close(r.secondArrived)
		waitClaimRace(r.firstWritten)
		updated, err := claim()
		close(r.secondWritten)
		return updated, err
	default:
		return claim()
	}
}

func waitClaimRace(done <-chan struct{}) {
	select {
	case <-done:
	case <-time.After(claimRaceWait):
	}
}

// racingClaimStore is one controller process's view of the shared Bolt
// store whose step claims take part in race.
type racingClaimStore struct {
	*store.BoltStore
	race *claimRace
}

func (s *racingClaimStore) UpdateOperation(expectedRevision uint64, next store.OperationRecord) (store.StoredOperation, error) {
	write := func() (store.StoredOperation, error) { return s.BoltStore.UpdateOperation(expectedRevision, next) }
	if !isClaim(next) {
		return write()
	}
	return s.race.write(write)
}

// startRacingController starts a fresh controller process, with its own
// in-process guard, whose step claims take part in race.
func (e *faultEnv) startRacingController(t *testing.T, race *claimRace) *Engine {
	t.Helper()
	process := &racingClaimStore{BoltStore: e.fixture.store, race: race}
	engine, err := NewEngine(process, e.registry, e.fixture.engine.schemas, e.fixture.engine.definitions, e.fixture.authorizer, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

// markRunning moves the accepted operation to running, so the next write
// of either controller is the claim of its pending first step.
func (e *faultEnv) markRunning(t *testing.T) store.StoredOperation {
	t.Helper()
	accepted := e.stored(t)
	next := accepted.Record
	next.Status = protocolstate.OperationRunning
	running, err := e.fixture.store.UpdateOperation(accepted.Revision, next)
	if err != nil {
		t.Fatal(err)
	}
	return running
}

// advanceConcurrently advances the operation once from every engine at the
// same time and returns the errors the advances reported, in engine order.
func advanceConcurrently(engines []*Engine, operationID string) []error {
	errs := make([]error, len(engines))
	var wg sync.WaitGroup
	for i, engine := range engines {
		wg.Add(1)
		go func(i int, engine *Engine) {
			defer wg.Done()
			_, errs[i] = engine.Advance(context.Background(), operationID)
		}(i, engine)
	}
	wg.Wait()
	return errs
}

// splitClaimOutcomes separates the advances that succeeded from those that
// lost on the store revision, and reports any other error as unexpected.
func splitClaimOutcomes(errs []error) (succeeded, conflicts int, unexpected []error) {
	for _, err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, store.ErrRevisionConflict) && err.Error() == "operation revision conflict":
			conflicts++
		default:
			unexpected = append(unexpected, err)
		}
	}
	return succeeded, conflicts, unexpected
}

// TestFaultStaleClaimFromSecondControllerIsRejected races two controller
// processes, each with its own in-process guard, on one stored revision of
// a running operation whose step is pending. Both compute the claim from
// that revision. A mutating step may be dispatched only after its attempt is
// durably claimed (operations.md section 5) and must not run concurrently by
// accident (section 13), so exactly one claim may land and reach the
// provider. The other must be refused with the store's revision conflict and
// must leave no write behind.
func TestFaultStaleClaimFromSecondControllerIsRejected(t *testing.T) {
	env := newFaultEnv(t, completedReplies(2)...)
	running := env.markRunning(t)
	race := newClaimRace()
	engines := []*Engine{env.startRacingController(t, race), env.startRacingController(t, race)}

	succeeded, conflicts, unexpected := splitClaimOutcomes(advanceConcurrently(engines, env.id))
	if succeeded != 1 || conflicts != 1 || len(unexpected) != 0 {
		t.Errorf("racing claims: %d succeeded, %d revision conflicts, unexpected %v; want 1 succeeded and 1 %q", succeeded, conflicts, unexpected, "operation revision conflict")
	}
	expectFaultState(t, "after racing claims", env.state(t),
		faultState{Operation: protocolstate.OperationRunning, Step: protocolstate.StepSucceeded, Attempt: 1, Calls: 1, Effects: 1})
	if got, want := env.stored(t).Revision, running.Revision+2; got != want {
		t.Errorf("stored revision = %d, want %d (the winner's claim and result only)", got, want)
	}

	if _, err := env.startController(t, crashPoint{}).Run(context.Background(), env.id); err != nil {
		t.Fatal(err)
	}
	expectFaultState(t, "after completion", env.state(t),
		faultState{Operation: protocolstate.OperationSucceeded, Step: protocolstate.StepSucceeded, Attempt: 1, Calls: 1, Effects: 1})
}
