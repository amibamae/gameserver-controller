package main

import "fmt"

// pointOfNoReturnOperations are the operation types whose cancellation stops
// at the dispatch of a named step (operation-catalog.md section 3.9).
var pointOfNoReturnOperations = map[string]bool{"server.restore": true, "server.destroy": true}

// cancelRefusedStatuses are the operation statuses that refuse a new cancel
// request: the terminal statuses and needs_operator.
var cancelRefusedStatuses = map[string]bool{"succeeded": true, "failed": true, "cancelled": true, "needs_operator": true}

// cancelAcceptedStatuses map each status that accepts a new cancel request to
// the status the operation has after the request is recorded.
var cancelAcceptedStatuses = map[string]string{
	"pending": "cancellation_requested", "running": "cancellation_requested",
	"waiting": "cancellation_requested", "reconciling": "reconciling",
}

// evaluateManagementCancelDecision is the reference evaluator for the cancel
// decision order in management-api/authorization.md section 2.2.
func evaluateManagementCancelDecision(_ *protocolPackage, fixture map[string]any) (map[string]any, error) {
	input := asObject(fixture["input"])
	operations, err := cancelFixtureOperations(input)
	if err != nil {
		return nil, err
	}
	evaluations := []any{}
	for _, raw := range arrayValue(input, "evaluations") {
		request := asObject(raw)
		decision := decideCancel(operations[stringValue(request, "operation_id")], newManagementDecisionScopes(request))
		decision["case_id"] = stringValue(request, "case_id")
		evaluations = append(evaluations, decision)
	}
	return map[string]any{"evaluations": evaluations}, nil
}

type cancelFixtureOperation struct {
	operationType, environment, server, status string
	requested, pastPointOfNoReturn             bool
}

func cancelFixtureOperations(input map[string]any) (map[string]*cancelFixtureOperation, error) {
	operations := map[string]*cancelFixtureOperation{}
	for _, raw := range arrayValue(input, "operations") {
		value := asObject(raw)
		operation := &cancelFixtureOperation{
			operationType: stringValue(value, "operation_type"), environment: stringValue(value, "environment_id"),
			server: stringValue(value, "server_id"), status: stringValue(value, "status"),
			requested: stringValue(value, "cancellation_requested_at") != "", pastPointOfNoReturn: boolValue(value, "point_of_no_return_dispatched"),
		}
		if err := operation.validate(stringValue(value, "operation_id")); err != nil {
			return nil, err
		}
		operations[stringValue(value, "operation_id")] = operation
	}
	return operations, nil
}

func (o *cancelFixtureOperation) validate(operationID string) error {
	_, accepted := cancelAcceptedStatuses[o.status]
	if !accepted && !cancelRefusedStatuses[o.status] && o.status != "cancellation_requested" {
		return fmt.Errorf("cancel fixture operation %q has unknown status %q", operationID, o.status)
	}
	if o.pastPointOfNoReturn && !pointOfNoReturnOperations[o.operationType] {
		return fmt.Errorf("cancel fixture operation %q of type %q has no point of no return", operationID, o.operationType)
	}
	if o.status == "cancellation_requested" && !o.requested {
		return fmt.Errorf("cancel fixture operation %q is cancellation_requested without cancellation_requested_at", operationID)
	}
	return nil
}

// newManagementDecisionScopes reads a case's actor scopes as
// permission/environment/resource triples.
func newManagementDecisionScopes(request map[string]any) map[[3]string]bool {
	scopes := map[[3]string]bool{}
	for _, rawScope := range arrayValue(request, "actor_scopes") {
		scope := asObject(rawScope)
		scopes[[3]string{stringValue(scope, "permission"), stringValue(scope, "environment_id"), stringValue(scope, "resource_id")}] = true
	}
	return scopes
}

func decideCancel(operation *cancelFixtureOperation, scopes map[[3]string]bool) map[string]any {
	switch {
	case operation == nil || !scopes[[3]string{"server.inspect", operation.environment, operation.server}]:
		return cancelDecision(404, "", false, "")
	case !scopes[[3]string{operation.operationType, operation.environment, operation.server}]:
		return cancelDecision(403, "core.authorization.denied", false, "")
	case operation.requested:
		return cancelDecision(202, "", false, operation.status)
	case operation.notCancellable():
		return cancelDecision(409, "core.operation.not_cancellable", false, "")
	default:
		return cancelDecision(202, "", true, cancelAcceptedStatuses[operation.status])
	}
}

// notCancellable reports whether a new request must be refused: the
// operation is terminal or needs an operator, is a define, or has passed its
// point of no return.
func (o *cancelFixtureOperation) notCancellable() bool {
	return cancelRefusedStatuses[o.status] || o.operationType == "server.define" || o.pastPointOfNoReturn
}

func cancelDecision(status int, code string, recorded bool, resulting string) map[string]any {
	decision := map[string]any{"status": jsonInt(status), "error_code": nil, "cancellation_recorded": recorded, "resulting_status": nil}
	if code != "" {
		decision["error_code"] = code
	}
	if resulting != "" {
		decision["resulting_status"] = resulting
	}
	return decision
}

func init() {
	registerEvaluator(evaluateManagementCancelDecision, "management.operations.cancel-decision")
}
