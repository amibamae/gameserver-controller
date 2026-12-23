package workflow

import (
	"encoding/json"
	"time"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// readinessSubject is the exact server, environment and instance that a
// success result's readiness assertion must name.
type readinessSubject struct {
	serverID, environmentID string
	instanceRef             json.RawMessage
}

func serverReadinessSubject(server store.LogicalServer) readinessSubject {
	return readinessSubject{serverID: server.ServerID, environmentID: server.EnvironmentID, instanceRef: server.InstanceRef}
}

// resultReadinessBound reports whether raw is a schema-valid readiness
// assertion that names subject and is current at the given time. A
// server.start, server.provision, server.backup or server.restore result must
// pass it to make the server ready. server.recover has its own check.
func resultReadinessBound(raw json.RawMessage, subject readinessSubject, schemas schemaRuntime, at time.Time) bool {
	if !isObject(raw) || schemas.ValidateJSON("urn:gameserver-controller:"+schemas.ProtocolVersion()+":lifecycle:readiness-assertion", raw) != nil {
		return false
	}
	var assertion readinessAssertion
	if json.Unmarshal(raw, &assertion) != nil ||
		assertion.ServerID != subject.serverID || assertion.EnvironmentID != subject.environmentID {
		return false
	}
	return equalJSON(assertion.InstanceRef, subject.instanceRef) && readinessIsCurrent(assertion, at)
}

// readinessIsCurrent reports whether the assertion was observed no later than
// at and expires after it.
func readinessIsCurrent(assertion readinessAssertion, at time.Time) bool {
	observed, observedErr := time.Parse(time.RFC3339Nano, assertion.ObservedAt)
	expires, expiresErr := time.Parse(time.RFC3339Nano, assertion.ExpiresAt)
	return observedErr == nil && expiresErr == nil && !observed.After(at) && expires.After(at)
}
