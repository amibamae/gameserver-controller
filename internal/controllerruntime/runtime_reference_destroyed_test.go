package controllerruntime

import (
	"reflect"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/approval"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// TestReferenceControllerRefusesToReprovisionADestroyedServer destroys the
// reference server through a normally built controller and tries to
// provision it again. The workflow requires a destroyed server to be
// recreated from a verified backup, and the reference profile does not
// offer provision-time restore, so both requests are refused at planning
// without an adapter call and the server stays destroyed.
func TestReferenceControllerRefusesToReprovisionADestroyedServer(t *testing.T) {
	c, controller := openInterruptibleReferenceController(t)
	backup, stopped := prepareInterruptibleBackup(t, c, controller)
	manager, err := approval.NewManager(controller.Store)
	if err != nil {
		t.Fatal(err)
	}
	exact := grantReferenceApproval(t, manager, approval.Plan{Action: "server.destroy", ServerID: referenceServer,
		EnvironmentID: referenceEnvironment, InstanceRef: stopped.InstanceRef, BackupID: backup.OperationID,
		BackupProfile: referenceStorage, DataGenerationID: stopped.DataGenerationID})
	runReferenceOperation(t, c.ctx, controller, "server.destroy", referenceDestroyRequest(backup.OperationID, exact))
	requireReferenceServerState(t, controller, protocolstate.ServerDestroyed)

	fromBackup := referenceProvisionRequest()
	fromBackup["restore_backup_id"] = backup.OperationID
	before := referenceCallCounts(t, c.f.dir)
	for _, refused := range []struct {
		key        string
		parameters referenceDocument
		want       string
	}{
		{"reprovision", referenceProvisionRequest(), "server.provision of a destroyed logical server requires a verified restore backup"},
		{"reprovision-from-backup", fromBackup,
			"reference provision supports only a fresh host without request-specific backup, network, firewall, SSH, secret or label overrides"},
	} {
		_, _, err := acceptKeyedReferenceOperation(t, c.ctx, controller, referenceRequest{"server.provision", refused.key, refused.parameters})
		if err == nil || !strings.Contains(err.Error(), refused.want) {
			t.Fatalf("%s = %v, want refusal containing %q", refused.key, err, refused.want)
		}
	}
	if after := referenceCallCounts(t, c.f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("refused re-provision reached adapters: %v -> %v", before, after)
	}
	requireReferenceServerState(t, controller, protocolstate.ServerDestroyed)
}
