package controllerruntime

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
	bolt "go.etcd.io/bbolt"
)

const (
	referenceOlderProtocol = "0.20.0-draft"
	referenceOlderPackage  = "fixture-older-schema-package"
)

// The temporary store models an interrupted operation accepted by an older
// controller. A normal restart must preserve its contract and external intent.
func TestReferenceControllerSuspendsInterruptedCreateForUnavailableProtocol(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reference process adapters require Unix executable file modes")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	fixture, id, providerKey := prepareReferenceInterruptedCreate(t, ctx)
	plantReferenceOlderProtocol(t, fixture.dir, id)

	controller := fixture.open(t, false)
	cleanupReferenceController(t, controller)
	if controller.Schemas.ProtocolVersion() == referenceOlderProtocol {
		t.Fatal("older fixture protocol is loaded by the restarted controller")
	}
	recovered := assertReferenceRecoveredCreate(t, controller, id)
	if recovered.ProtocolVersion != referenceOlderProtocol || recovered.SchemaPackageRevision != referenceOlderPackage {
		t.Fatalf("recovered operation lost its recorded protocol or package: %q / %q", recovered.ProtocolVersion, recovered.SchemaPackageRevision)
	}

	controller.StartRunner(ctx, nil)
	suspended := waitReferenceOperationState(t, ctx, controller, id, protocolstate.OperationNeedsOperator)
	assertRecordedProtocolSuspension(t, recovered, suspended)
	assertReferenceLock(t, controller.Store, id)
	assertReferenceUnknownCapacity(t, controller.Store, id, providerKey)
	assertReferenceNoRestartDispatch(t, fixture.dir, providerKey)
}

func plantReferenceOlderProtocol(t *testing.T, directory, id string) {
	t.Helper()
	withReferenceBolt(t, directory, false, func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte("operations"))
		if bucket == nil {
			return errors.New("reference store has no operation bucket")
		}
		key := []byte(id)
		var stored map[string]json.RawMessage
		if err := json.Unmarshal(bucket.Get(key), &stored); err != nil {
			return err
		}
		record, err := withJSONMember(stored["record"], "protocol_version", strconv.Quote(referenceOlderProtocol))
		if err != nil {
			return err
		}
		record, err = withJSONMember(record, "schema_package_revision", strconv.Quote(referenceOlderPackage))
		if err != nil {
			return err
		}
		stored["record"] = record
		data, err := json.Marshal(stored)
		if err != nil {
			return err
		}
		return bucket.Put(key, data)
	})
}

func assertRecordedProtocolSuspension(t *testing.T, recovered, suspended store.OperationRecord) {
	t.Helper()
	assertReferenceUpgradeIdentity(t, recovered, suspended)
	if !reflect.DeepEqual(recovered.Steps, suspended.Steps) || len(suspended.Result) != 0 || suspended.CompletedAt != nil {
		t.Fatal("protocol incompatibility changed the recorded steps or produced a terminal result")
	}
	assertReferenceProblem(t, suspended.Error, referenceDocument{
		"code": "core.compatibility.protocol_version_unavailable", "category": "safety_blocked",
		"message":      "The operation's recorded protocol version is not loaded by this controller.",
		"operation_id": recovered.OperationID, "retryable": false,
		"recovery": referenceDocument{"action": "operator_review", "operator_required": true},
	})
}
