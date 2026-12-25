package workflow

import (
	"errors"

	"github.com/amibamae/gameserver-controller/internal/panicguard"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// holdAfterPanic suspends an operation whose advancement panicked, so an
// operator decides what happens instead of the runner retrying it forever. A
// step that was already claimed becomes outcome_unknown, as after a crash. It
// returns the panic, joined with any reason the hold could not be recorded.
//
// A pending operation cannot be suspended. It has not started, so it stays
// pending and the next scan retries it. A terminal one is already decided.
func (e *Engine) holdAfterPanic(operationID string, contained *panicguard.Error) (store.StoredOperation, error) {
	current, err := e.store.GetOperation(operationID)
	if err != nil {
		return store.StoredOperation{}, errors.Join(contained, err)
	}
	if protocolstate.IsTerminalOperation(current.Record.Status) {
		return current, contained
	}
	held, err := e.suspend(current, "core.workflow.internal_error", "The controller failed unexpectedly while advancing this operation.")
	if err != nil {
		return current, errors.Join(contained, err)
	}
	return held, contained
}
