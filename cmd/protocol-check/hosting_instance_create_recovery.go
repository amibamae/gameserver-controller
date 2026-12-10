package main

const (
	hostingInstanceCreateInputSchemaID = "urn:gameserver-controller:0.21.0-draft:hosting:instance-create-input"
	hostingInstanceFindInputSchemaID   = "urn:gameserver-controller:0.21.0-draft:hosting:instance-find-by-resource-key-input"
	hostingInstanceFindOutputSchemaID  = "urn:gameserver-controller:0.21.0-draft:hosting:instance-find-by-resource-key-output"
)

func evaluateInstanceCreateRecovery(pkg *protocolPackage, fixture map[string]any) (map[string]any, error) {
	input := asObject(fixture["input"])
	createRequest := asObject(input["create_request"])
	createValid := pkg.validateSchema(hostingInstanceCreateInputSchemaID, createRequest) == nil
	resourceKey := stringValue(createRequest, "resource_key")

	lookups := make([]any, 0, len(arrayValue(input, "lookups")))
	for _, rawLookup := range arrayValue(input, "lookups") {
		lookup := asObject(rawLookup)
		output := asObject(lookup["output"])
		lookupInput := map[string]any{"resource_key": resourceKey}
		inputValid := pkg.validateSchema(hostingInstanceFindInputSchemaID, lookupInput) == nil
		outputValid := pkg.validateSchema(hostingInstanceFindOutputSchemaID, output) == nil
		bound := resourceKey != "" && stringValue(output, "resource_key") == resourceKey
		matches := arrayValue(output, "matches")
		schemaValid := inputValid && outputValid
		exactMatch := hasExactRecoveryInstance(matches, recoveryScope{
			adapterID:     stringValue(input, "create_step_adapter_id"),
			environmentID: stringValue(createRequest, "environment_id"),
		})
		reconciled := createValid && schemaValid && bound && exactMatch
		lookups = append(lookups, map[string]any{
			"case_id":              stringValue(lookup, "case_id"),
			"schema_valid":         schemaValid,
			"match_count":          len(matches),
			"reconcile_as_created": reconciled,
			"retry_create":         false,
			"operator_review":      !reconciled,
		})
	}
	return map[string]any{
		"create_request_schema_valid": createValid,
		"lookups":                     lookups,
		// The controller never resends a create whose dispatch may have
		// happened, whatever the lookup returns (hosting.md section 2.1).
		"create_resent_after_uncertain_dispatch": false,
	}, nil
}

// recoveryScope is the adapter and environment of the create step whose
// response was lost.
type recoveryScope struct{ adapterID, environmentID string }

// adoptableRecoveryStates are the provider states in which one exact match
// may be adopted as the created instance.
var adoptableRecoveryStates = map[string]bool{"creating": true, "active": true, "stopped": true}

// hasExactRecoveryInstance reports whether the lookup returned exactly one
// match that belongs to the create step's adapter and environment and is in
// an adoptable state.
func hasExactRecoveryInstance(matches []any, scope recoveryScope) bool {
	if len(matches) != 1 || scope.adapterID == "" {
		return false
	}
	match := asObject(matches[0])
	ref := asObject(match["instance_ref"])
	if stringValue(ref, "resource_kind") != "instance" || stringValue(ref, "external_id") == "" {
		return false
	}
	sameScope := stringValue(ref, "adapter_id") == scope.adapterID && stringValue(ref, "environment_id") == scope.environmentID
	return sameScope && adoptableRecoveryStates[stringValue(match, "state")]
}

func init() {
	registerEvaluator(evaluateInstanceCreateRecovery, "hosting.instance.find-by-resource-key.create-recovery")
}
