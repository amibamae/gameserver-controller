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

// eventsBeforeRegister is the number of recoverEvents whose evidence exists
// before the registration is sent.
const eventsBeforeRegister = 4

// recoverEvents lists the evidence times a server.recover result publishes, in
// the only order that proves a recovery. An unreadable output leaves an empty
// time, which checkEventOrder refuses.
func recoverEvents(operation store.OperationRecord) []recoverEvent {
	drain, _ := recoverProxyOutput(operation, recoverDrainStep)
	save, _ := recoverSaveOutput(operation)
	restart, _ := recoverRestartOutputOf(operation)
	sent, _ := sentAssertion(operation)
	register, _ := recoverProxyOutput(operation, recoverRegisterStep)
	return []recoverEvent{
		{"backend drain", drain.ObservedAt},
		{"game save", save.SavedAt},
		{"clean restart", restart.ObservedAt},
		{"readiness of the new runtime", sent.ObservedAt},
		{"backend registration", register.ObservedAt},
	}
}

// sentAssertion is the readiness assertion the registration was sent with.
func sentAssertion(operation store.OperationRecord) (registeredAssertion, error) {
	var sent registeredAssertion
	if json.Unmarshal(stepField(operationStep(operation, recoverRegisterStep).ResolvedInput, "readiness_assertion"), &sent) != nil {
		return registeredAssertion{}, errors.New("registration carries no readiness assertion")
	}
	return sent, nil
}

// checkEventOrder requires each stage's evidence to be no older than the
// stage before it. The steps are dispatched in this order, but an adapter can
// still answer with an old observation. The comparison is exact, because the
// protocol's typed-recover vectors accept no clock-skew allowance between
// stages. So a good recovery is refused when one stage's clock runs behind
// the clock of the stage before it. The registration gate checks the stages it
// can already see, so routing does not return first. The restart gate does not:
// a refusal there would leave the server failed, which server.recover cannot
// leave, while a refusal after the restart leaves it degraded.
func checkEventOrder(events []recoverEvent) error {
	var last time.Time
	previous := ""
	for _, event := range events {
		at, err := time.Parse(time.RFC3339Nano, event.at)
		if err != nil {
			return fmt.Errorf("%s has no valid observation time", event.name)
		}
		if at.Before(last) {
			return fmt.Errorf("%s was observed before the %s", event.name, previous)
		}
		last, previous = at, event.name
	}
	return nil
}

// checkRecoverOrder requires every stage in order, and the registration to
// fall inside the readiness assertion it was sent with and not after now. A
// proxy clock ahead of the controller's can therefore refuse a registration
// that did happen.
func checkRecoverOrder(operation store.OperationRecord, now time.Time) error {
	sent, err := sentAssertion(operation)
	if err != nil {
		return err
	}
	events := recoverEvents(operation)
	if err := checkEventOrder(events); err != nil {
		return err
	}
	registered := events[len(events)-1].at
	if !observedBefore(registered, mustParseTime(sent.ExpiresAt)) {
		return errors.New("backend registration was not observed before its readiness assertion expired")
	}
	if mustParseTime(registered).After(now) {
		return errors.New("backend registration was observed in the future")
	}
	return nil
}
