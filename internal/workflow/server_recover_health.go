package workflow

import (
	"encoding/json"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// recoverHealthResult is one check of a health observation.
type recoverHealthResult struct {
	CheckID string `json:"check_id"`
	Result  string `json:"result"`
}

// recoverHealthResults returns the result of each requested health check. It
// returns false unless the observation holds exactly one known result for
// every requested check and nothing else.
func recoverHealthResults(operation store.OperationRecord) (map[string]string, bool) {
	step := operationStep(operation, recoverHealthStep)
	var asked struct {
		CheckIDs []string `json:"required_check_ids"`
	}
	var observed struct {
		Results []recoverHealthResult `json:"check_results"`
	}
	if json.Unmarshal(step.Input, &asked) != nil || json.Unmarshal(step.Output, &observed) != nil {
		return nil, false
	}
	results := make(map[string]string, len(observed.Results))
	for _, check := range observed.Results {
		results[check.CheckID] = check.Result
	}
	for _, id := range asked.CheckIDs {
		if !knownHealthResult(results[id]) {
			return nil, false
		}
	}
	// Every requested check has a result, so equal lengths leave no room for
	// a repeated or unrequested one.
	return results, len(observed.Results) == len(asked.CheckIDs)
}

func knownHealthResult(result string) bool {
	switch result {
	case "pass", "warn", "fail", "unknown":
		return true
	}
	return false
}

// derivedHealth is the health a complete set of check results supports, by
// the protocol's rule: a failure is unhealthy, otherwise an unknown result is
// unknown, otherwise a warning is degraded. An incomplete set never gets here,
// even with a failure in it, because the protocol requires one result for
// every requested check.
func derivedHealth(results map[string]string) string {
	seen := make(map[string]bool, len(results))
	for _, result := range results {
		seen[result] = true
	}
	switch {
	case seen["fail"]:
		return "unhealthy"
	case seen["unknown"]:
		return "unknown"
	case seen["warn"]:
		return "degraded"
	}
	return "healthy"
}

// checkRecoverHealthEvidence refuses a health verdict that its own check
// results do not support, so a wrong verdict cannot drain and restart a
// working server.
func checkRecoverHealthEvidence(operation store.OperationRecord, reported string) error {
	results, complete := recoverHealthResults(operation)
	if !complete {
		return refuseRecovery("The game health check did not return exactly one result for each requested check, so its verdict was not trusted; no drain, save or restart was issued.")
	}
	if derivedHealth(results) != reported {
		return refuseRecovery("The game health check reported a health that its own check results do not support; no drain, save or restart was issued.")
	}
	return nil
}
