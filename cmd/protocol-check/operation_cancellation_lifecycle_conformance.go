package main

import (
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// cancellationPointOfNoReturn names, for each cancellable operation type, the
// step whose dispatch ends cancellation, or "" when there is none
// (operation-catalog.md section 3.9).
var cancellationPointOfNoReturn = map[string]string{
	"server.provision": "", "server.start": "", "server.stop": "", "server.backup": "",
	"server.restore": "game.restore", "server.destroy": "hosting.instance.destroy", "server.recover": "",
}

// evaluateOperationsCancellationLifecycleEffect is the reference evaluator for
// the lifecycle effect of an applied cancellation (lifecycle.md section 4.1).
func evaluateOperationsCancellationLifecycleEffect(fixture map[string]any) (map[string]any, error) {
	evaluations := []any{}
	for _, raw := range arrayValue(asObject(fixture["input"]), "evaluations") {
		effect, err := cancellationLifecycleEffect(asObject(raw))
		if err != nil {
			return nil, err
		}
		evaluations = append(evaluations, effect)
	}
	return map[string]any{"evaluations": evaluations}, nil
}

type cancellationCase struct {
	id, operationType, before, at, success string
	dispatched, unknown                    int
	stepsRemaining, pastPointOfNoReturn    bool
}

func newCancellationCase(value map[string]any) (cancellationCase, error) {
	c := cancellationCase{
		id: stringValue(value, "case_id"), operationType: stringValue(value, "operation_type"),
		before: stringValue(value, "lifecycle_before_operation"), at: stringValue(value, "lifecycle_at_cancellation"),
		success: stringValue(value, "success_lifecycle_state"), stepsRemaining: boolValue(value, "steps_remaining"),
	}
	pointOfNoReturn, cancellable := cancellationPointOfNoReturn[c.operationType]
	if !cancellable {
		return c, fmt.Errorf("cancellation case %q: %s is not cancellable", c.id, c.operationType)
	}
	for _, raw := range arrayValue(value, "dispatched_mutating_steps") {
		step := asObject(raw)
		switch stringValue(step, "outcome") {
		case "confirmed":
		case "unknown":
			c.unknown++
		default:
			return c, fmt.Errorf("cancellation case %q: step outcome must be confirmed or unknown", c.id)
		}
		c.dispatched++
		c.pastPointOfNoReturn = c.pastPointOfNoReturn || (pointOfNoReturn != "" && stringValue(step, "capability") == pointOfNoReturn)
	}
	return c, nil
}

func cancellationLifecycleEffect(value map[string]any) (map[string]any, error) {
	c, err := newCancellationCase(value)
	if err != nil {
		return nil, err
	}
	if c.pastPointOfNoReturn && c.stepsRemaining {
		return nil, fmt.Errorf("cancellation case %q: %s has passed its point of no return", c.id, c.operationType)
	}
	switch {
	case c.unknown > 0:
		return c.effect("needs_operator", nil), nil
	case !c.stepsRemaining:
		return c.effect("succeeded", c.success), nil
	case c.dispatched == 0:
		return c.transition(c.before)
	default:
		return c.transition(string(protocolstate.ServerFailed))
	}
}

// transition applies a cancellation's lifecycle change, which must be the
// unchanged state or a listed transition.
func (c cancellationCase) transition(to string) (map[string]any, error) {
	if c.at != to && !protocolstate.CanTransitionServer(protocolstate.ServerState(c.at), protocolstate.ServerState(to)) {
		return nil, fmt.Errorf("cancellation case %q: no transition from %q to %q", c.id, c.at, to)
	}
	return c.effect("cancelled", to), nil
}

func (c cancellationCase) effect(status string, lifecycle any) map[string]any {
	return map[string]any{
		"case_id": c.id, "operation_status": status, "cancelled": status == "cancelled",
		"server_lifecycle_state": lifecycle, "partial_effects_visible": c.dispatched > 0,
		"rollback_performed": false, "additional_dispatches": jsonInt(0),
	}
}

func init() {
	registerEvaluator(withoutPackage(evaluateOperationsCancellationLifecycleEffect), "operations.cancellation.lifecycle-effect")
}
