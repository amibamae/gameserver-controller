package main

import (
	"fmt"
	"reflect"
	"time"
)

// Register the typed server.recover result evaluator defined in this file.
func init() {
	registerEvaluator(evaluateTypedRecoverResult,
		"operations.typed-recover-result",
		"operations.typed-recover-same-runtime",
		"operations.typed-recover-register-before-readiness")
}

// recoverTimeline is the order of the evidence a server.recover result
// records, as parsed times.
type recoverTimeline struct {
	drained, saved, restarted, ready, expires, registered, completed time.Time
}

// recoverTimelineFields names each timeline time by its place in the
// operation, so a parse failure names the field.
func recoverTimelineFields(operation map[string]any) []struct {
	name, value string
} {
	data := operationData(operation)
	assertion := asObject(data["readiness_assertion"])
	return []struct{ name, value string }{
		{"proxy_drain.observed_at", stringValue(asObject(data["proxy_drain"]), "observed_at")},
		{"game_save.saved_at", stringValue(asObject(data["game_save"]), "saved_at")},
		{"restart.observed_at", stringValue(asObject(data["restart"]), "observed_at")},
		{"readiness_assertion.observed_at", stringValue(assertion, "observed_at")},
		{"readiness_assertion.expires_at", stringValue(assertion, "expires_at")},
		{"proxy_registration.observed_at", stringValue(asObject(data["proxy_registration"]), "observed_at")},
		{"completed_at", stringValue(operation, "completed_at")},
	}
}

func parseRecoverTimeline(operation map[string]any) (recoverTimeline, error) {
	fields := recoverTimelineFields(operation)
	times := make([]time.Time, len(fields))
	for i, field := range fields {
		parsed, err := parseTime(field.value)
		if err != nil {
			return recoverTimeline{}, fmt.Errorf("server.recover %s: %w", field.name, err)
		}
		times[i] = parsed
	}
	return recoverTimeline{
		drained: times[0], saved: times[1], restarted: times[2], ready: times[3],
		expires: times[4], registered: times[5], completed: times[6],
	}, nil
}

// evaluateTypedRecoverResult evaluates the conformance fixtures
// operations.typed-recover-result, operations.typed-recover-same-runtime
// and operations.typed-recover-register-before-readiness.
func evaluateTypedRecoverResult(pkg *protocolPackage, fixture map[string]any) (map[string]any, error) {
	operation := asObject(asObject(fixture["input"])["recover_operation"])
	if err := pkg.validateSchema("urn:gameserver-controller:0.21.0-draft:operations:operation", operation); err != nil {
		return nil, fmt.Errorf("server.recover operation does not match schema: %w", err)
	}
	timeline, err := parseRecoverTimeline(operation)
	if err != nil {
		return nil, err
	}
	targetBound := recoverTargetBound(operation)
	runtimeReplaced := recoverRuntimeReplaced(operationData(operation))
	mutationsOrdered := recoverMutationsOrdered(timeline)
	registeredAfterReadiness := recoverRegisteredAfterReadiness(timeline)
	return map[string]any{
		"schemas_valid":                    true,
		"target_bound":                     targetBound,
		"runtime_replaced":                 runtimeReplaced,
		"mutations_ordered":                mutationsOrdered,
		"registered_after_fresh_readiness": registeredAfterReadiness,
		"recovery_proven":                  targetBound && runtimeReplaced && mutationsOrdered && registeredAfterReadiness,
	}, nil
}

// recoverTargetBound: the result names the target server on the same
// instance the request expected, and the readiness assertion names it too.
func recoverTargetBound(operation map[string]any) bool {
	target := asObject(operation["target"])
	data := operationData(operation)
	assertion := asObject(data["readiness_assertion"])
	sameServer := stringValue(data, "server_id") == stringValue(target, "server_id") &&
		stringValue(data, "environment_id") == stringValue(target, "environment_id")
	sameInstance := reflect.DeepEqual(data["instance_ref"], operationParameters(operation)["expected_instance_ref"]) &&
		reflect.DeepEqual(data["instance_ref"], target["instance_ref"])
	return sameServer && sameInstance && recoverAssertionNamesServer(assertion, data)
}

func recoverAssertionNamesServer(assertion, data map[string]any) bool {
	return stringValue(assertion, "server_id") == stringValue(data, "server_id") &&
		stringValue(assertion, "environment_id") == stringValue(data, "environment_id") &&
		reflect.DeepEqual(assertion["instance_ref"], data["instance_ref"])
}

// recoverRuntimeReplaced: the restart replaced the previous runtime.
func recoverRuntimeReplaced(data map[string]any) bool {
	return stringValue(data, "runtime_id") != stringValue(data, "previous_runtime_id")
}

// recoverMutationsOrdered: the backend was drained before the save, the
// save preceded the restart, and readiness followed the restart.
func recoverMutationsOrdered(timeline recoverTimeline) bool {
	return !timeline.saved.Before(timeline.drained) &&
		!timeline.restarted.Before(timeline.saved) &&
		!timeline.ready.Before(timeline.restarted)
}

// recoverRegisteredAfterReadiness: the backend was re-registered after the
// readiness observation and before the assertion expired, and the
// operation completed after the registration.
func recoverRegisteredAfterReadiness(timeline recoverTimeline) bool {
	return !timeline.registered.Before(timeline.ready) &&
		timeline.registered.Before(timeline.expires) &&
		!timeline.completed.Before(timeline.registered)
}
