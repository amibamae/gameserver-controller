package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// recoverEvent is one stage of a recovery and the time its evidence reports.
type recoverEvent struct {
	name, at string
}

// recoverEvents lists the evidence times a server.recover result publishes, in
// the only order that proves a recovery. An unreadable output leaves an empty
// time, which checkRecoverOrder refuses.
func recoverEvents(operation store.OperationRecord, sent registeredAssertion) []recoverEvent {
	drain, _ := recoverProxyOutput(operation, recoverDrainStep)
	save, _ := recoverSaveOutput(operation)
	restart, _ := recoverRestartOutputOf(operation)
	register, _ := recoverProxyOutput(operation, recoverRegisterStep)
	return []recoverEvent{
		{"backend drain", drain.ObservedAt},
		{"game save", save.SavedAt},
		{"clean restart", restart.ObservedAt},
		{"readiness of the new runtime", sent.ObservedAt},
		{"backend registration", register.ObservedAt},
	}
}

// checkRecoverOrder requires each stage's evidence to be no older than the
// stage before it, and the registration to fall inside the readiness
// assertion it was sent with and not after now. The steps are dispatched in
// this order, but an adapter can still answer with an old observation. The
// comparison is exact, as in the protocol's typed-recover vectors, so an
// adapter whose clock lags another's can fail a good recovery.
func checkRecoverOrder(operation store.OperationRecord, now time.Time) error {
	var sent registeredAssertion
	if json.Unmarshal(stepField(operationStep(operation, recoverRegisterStep).ResolvedInput, "readiness_assertion"), &sent) != nil {
		return errors.New("registration carries no readiness assertion")
	}
	var last time.Time
	previous := ""
	for _, event := range recoverEvents(operation, sent) {
		at, err := time.Parse(time.RFC3339Nano, event.at)
		if err != nil {
			return fmt.Errorf("%s has no valid observation time", event.name)
		}
		if at.Before(last) {
			return fmt.Errorf("%s was observed before the %s", event.name, previous)
		}
		last, previous = at, event.name
	}
	if !last.Before(mustParseTime(sent.ExpiresAt)) {
		return errors.New("backend registration was not observed before its readiness assertion expired")
	}
	if last.After(now) {
		return errors.New("backend registration was observed in the future")
	}
	return nil
}
