package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/store"
	bolt "go.etcd.io/bbolt"
)

// Requirement L55: an unknown lifecycle or operation status fails with
// core.compatibility.unknown_state and causes no side effect. This plants an
// operation status the protocol does not define in the real store, as a newer
// controller or a damaged file could leave it, and starts the controller the
// normal way.
const plantedUnknownStatus = "paused"

// plantUnknownOperationStatus rewrites one stored operation's status and
// returns the stored bytes after the change.
func plantUnknownOperationStatus(t *testing.T, databasePath, operationID string) []byte {
	t.Helper()
	db, err := bolt.Open(databasePath, 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var planted []byte
	err = db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte("operations"))
		var envelope map[string]json.RawMessage
		if err := json.Unmarshal(bucket.Get([]byte(operationID)), &envelope); err != nil {
			return err
		}
		var record map[string]json.RawMessage
		if err := json.Unmarshal(envelope["record"], &record); err != nil {
			return err
		}
		record["status"] = json.RawMessage(`"` + plantedUnknownStatus + `"`)
		encodedRecord, err := json.Marshal(record)
		if err != nil {
			return err
		}
		envelope["record"] = encodedRecord
		if planted, err = json.Marshal(envelope); err != nil {
			return err
		}
		return bucket.Put([]byte(operationID), planted)
	})
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	return planted
}

func storedOperationBytes(t *testing.T, databasePath, operationID string) []byte {
	t.Helper()
	db, err := bolt.Open(databasePath, 0o600, &bolt.Options{Timeout: time.Second, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var value []byte
	if err := db.View(func(tx *bolt.Tx) error {
		value = append([]byte(nil), tx.Bucket([]byte("operations")).Get([]byte(operationID))...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestServeRefusesAStoreWithAnUnknownOperationStatus(t *testing.T) {
	value, configPath := servingConfig(t)
	submitter := issueTestKey(t, value.Controller.StateStore.Path)
	location := acceptWithoutRunning(t, value, configPath, submitter.Secret)
	operationID := strings.TrimPrefix(location, "/v1/operations/")
	planted := plantUnknownOperationStatus(t, value.Controller.StateStore.Path, operationID)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := serveTestHTTPS(ctx, value, configPath, io.Discard)
	const want = "verify operation recovery indexes: corrupt operation store: unknown protocol state: operation or step status"
	if !errors.Is(err, store.ErrUnknownState) || err.Error() != want {
		t.Fatalf("serve with an unknown stored operation status = %v, want %q wrapping %v", err, want, store.ErrUnknownState)
	}
	if ctx.Err() != nil {
		t.Fatal("serve ran until the deadline instead of refusing at startup")
	}
	if connection, dialErr := net.DialTimeout("tcp", value.Controller.ManagementAPI.ListenAddress, 200*time.Millisecond); dialErr == nil {
		connection.Close()
		t.Fatal("the management listener accepted a connection after a refused start")
	}
	if after := storedOperationBytes(t, value.Controller.StateStore.Path, operationID); !bytes.Equal(after, planted) {
		t.Fatalf("stored operation changed after the refused start:\n got %s\nwant %s", after, planted)
	}
}
