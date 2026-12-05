package workflow

import (
	"encoding/json"
	"errors"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// handleLifecycleDestroyed starts the replacement of a destroyed server
// (lifecycle.md 5.7) exactly as provisioning an unprovisioned one, but only
// for a request that may start from the destroyed state.
func (w *ServerProvisionWorkflow) handleLifecycleDestroyed(next store.LogicalServer, operation store.OperationRecord) (store.LogicalServer, bool, error) {
	var request provisionRequest
	if json.Unmarshal(operation.RequestSnapshot.Parameters, &request) != nil {
		return store.LogicalServer{}, false, errors.New("persisted provision request cannot be decoded")
	}
	if refusal := provisionStartRefusal(next, request); refusal != "" {
		return store.LogicalServer{}, false, errors.New(refusal)
	}
	return w.handleLifecycleUnprovisioned(next, operation)
}

// provisionStartRefusal explains why server.provision may not start from the
// stored server, or returns "" when it may. A provision starts from an
// unprovisioned server, or replaces a destroyed one. A replacement must
// restore a selected verified backup (lifecycle.md 5.7). Neither may have an
// attached instance.
func provisionStartRefusal(server store.LogicalServer, request provisionRequest) string {
	if len(server.InstanceRef) != 0 {
		return "server.provision requires an unprovisioned logical server without an attached instance"
	}
	switch server.LifecycleState {
	case protocolstate.ServerUnprovisioned:
		return ""
	case protocolstate.ServerDestroyed:
		if request.RestoreBackup == "" {
			return "server.provision of a destroyed logical server requires a verified restore backup"
		}
		return ""
	}
	return "server.provision requires an unprovisioned logical server without an attached instance"
}
