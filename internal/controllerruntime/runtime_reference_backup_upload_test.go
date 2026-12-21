package controllerruntime

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/capturestream"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// Stop the controller after storage applies the second PUT, before it
// receives a reply. A partial object and a durable but unacknowledged
// version are indistinguishable to recovery. Neither permits another PUT.
func TestReferenceControllerHoldsInterruptedUploadAcrossRestart(t *testing.T) {
	requireReferenceLocalStreams(t)
	for _, tc := range []struct {
		name    string
		partial bool
	}{
		{"partial object", true},
		{"complete object lost reply", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, controller := startVerifiedBackup(t)
			dir := prepareSecondObject(t, c.f.dir, tc.partial)
			request := referenceRequest{"server.backup", "interrupted-upload", referenceBackupRequest()}
			interrupted := c.interrupt(t, controller, "storage.object.put", request)
			id := interrupted.OperationID
			if id == c.good.OperationID {
				t.Fatal("second backup reused the verified operation")
			}
			key := referenceServer + "/" + id + "/" + referenceBackupDataSet
			assertSecondObject(t, dir, key, tc.partial)
			before := referenceCallCounts(t, c.f.dir)
			reopened := c.start(t)
			held := waitReferenceOperationState(t, c.ctx, reopened, id, protocolstate.OperationNeedsOperator)
			boundary := backupBoundary{"upload", "readback"}
			assertUncertainBackup(t, reopened, held, boundary)
			c.assertHeldReplay(t, reopened, request, id, boundary)
			calls := c.assertBackupEffects(t, before, []string{"storage.object.put", "storage.object.get", "storage.object.put"})
			assertUploadTarget(t, calls[2].Input, key)
			assertUploadTarget(t, referenceStep(t, held, referenceBackupStepID("upload")).ResolvedInput, key)
			assertSecondObject(t, dir, key, tc.partial)
		})
	}
}

func assertUploadTarget(t *testing.T, raw json.RawMessage, key string) {
	t.Helper()
	var input struct {
		Target struct{ Container, Key string }
		Size   int `json:"expected_size_bytes"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		t.Fatal(err)
	}
	if input.Target.Container != "reference-backups" || input.Target.Key != key || input.Size != len(referenceBackupWorld) {
		t.Fatalf("second upload target=%v size=%d, want key %q and the full capture", input.Target, input.Size, key)
	}
}

func prepareSecondObject(t *testing.T, root string, partial bool) string {
	t.Helper()
	dir := filepath.Join(root, referenceSecondObject)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if partial {
		if err := os.WriteFile(filepath.Join(dir, referencePartialPut), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func assertSecondObject(t *testing.T, dir, key string, partial bool) {
	t.Helper()
	want := referenceBackupWorld
	if partial {
		want = want[:len(want)/2]
	}
	data, err := os.ReadFile(filepath.Join(dir, referenceStoredObjectFile))
	if err != nil || string(data) != want {
		t.Fatalf("second object: got %d bytes, want %d: %v", len(data), len(want), err)
	}
	var ref referenceDocument
	err = referenceReadJSON(filepath.Join(dir, referenceStoredRefFile), &ref)
	if partial {
		if !os.IsNotExist(err) {
			t.Fatalf("partial object must have no published version, got %v (%v)", ref, err)
		}
		return
	}
	if err != nil || ref["key"] != key || ref["version_id"] != referenceBackupVersion {
		t.Fatalf("second object lost its exact key or version: %v (%v)", ref, err)
	}
}

// Exercise both storage outcomes without needing a native Linux process.
// Reusing the old key would route back to the first slot, not hide an overwrite.
func TestReferenceInterruptedUploadFixture(t *testing.T) {
	for _, partial := range []bool{false, true} {
		p := &referenceProvider{directory: t.TempDir()}
		first := putFixtureObject(t, p, "first", "verified world")
		dir := prepareSecondObject(t, p.directory, partial)
		second := putFixtureObject(t, p, "second", referenceBackupWorld)
		assertSecondObject(t, dir, "second", partial)
		if partial {
			if second["upload_state"] != "unknown" || second["object_ref"] != nil {
				t.Fatalf("partial write returned %v", second)
			}
		} else {
			checkFixtureObject(t, p, second, referenceBackupWorld)
		}
		checkFixtureObject(t, p, first, "verified world")
	}
}

func putFixtureObject(t *testing.T, p *referenceProvider, key, data string) referenceDocument {
	t.Helper()
	ctx := adapter.RequestContext{StreamTransfers: []capturestream.Reference{{TransferID: "upload"}}}
	ctx.SetStreamSources(map[string]io.ReadCloser{"upload": io.NopCloser(strings.NewReader(data))})
	input := referenceDocument{"target": referenceDocument{"key": key}}
	result, err := p.putObject(ctx, input, "2026-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func checkFixtureObject(t *testing.T, p *referenceProvider, result referenceDocument, want string) {
	t.Helper()
	if result["upload_state"] != "uploaded" || result["object_ref"] == nil {
		t.Fatalf("missing uploaded object: %v", result)
	}
	sink, err := os.CreateTemp(p.directory, "download-")
	if err != nil {
		t.Fatal(err)
	}
	ctx := adapter.RequestContext{StreamTransfers: []capturestream.Reference{{TransferID: "download"}}}
	ctx.SetStreamDestinations(map[string]io.WriteCloser{"download": sink})
	p.world = want
	_, err = p.getObject(ctx, referenceDocument{"object_ref": result["object_ref"]}, "2026-01-01T00:00:01Z")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(sink.Name())
	if err != nil || string(data) != want {
		t.Fatalf("stored bytes differ from %q: %v", want, err)
	}
}
