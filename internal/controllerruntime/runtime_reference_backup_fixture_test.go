package controllerruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// The scripted game and storage processes exchange real bytes over the
// production local stream transport. The stored object lives in the fixture
// directory so a restarted provider process still serves it.
const (
	referenceBackupWorld       = "synthetic reference world"
	referenceBackupDataSet     = "world"
	referenceBackupVersion     = "stored-v1"
	referenceStoredObjectFile  = "storage-object.bin"
	referenceStoredRefFile     = "storage-object-ref.json"
	referenceCorruptReadback   = "corrupt-readback"
	referenceShortCapture      = "short-capture"
	referenceSecondObject      = "second-object"
	referencePartialPut        = "partial-put"
	referenceBackupCheck       = "paper.level-dat"
	referenceLocalStreamFormat = "local-unix-stream-v1"
)

var referenceStreamDirections = map[string]string{
	"game.backup.capture":  "adapter_to_controller",
	"storage.object.put":   "controller_to_adapter",
	"storage.object.get":   "adapter_to_controller",
	"game.backup.validate": "controller_to_adapter",
	"game.restore":         "controller_to_adapter",
}

// applyReferenceBackupConstraints declares the game's persistent data and
// each streamed capability's direction. A streamed capability makes the
// adapter offer the local stream profile, which the controller may decline.
func applyReferenceBackupConstraints(descriptor *adapter.Descriptor, capability *adapter.Capability) {
	if capability.Name == "game.data.describe" {
		capability.Constraints = referenceDocument{"persistent_data_sets": []referenceDocument{{
			"game_release_id": referenceRelease, "data_set_ids": []string{referenceBackupDataSet},
			"supported_consistency_modes": []string{"offline"},
		}}}
	}
	direction, streamed := referenceStreamDirections[capability.Name]
	if !streamed {
		return
	}
	capability.Constraints = referenceDocument{"stream_transfer_direction": direction}
	descriptor.StreamTransportProfiles = []string{referenceLocalStreamFormat}
}

type referenceBackupHandler func(*referenceProvider, adapter.RequestContext, referenceDocument, string) (referenceDocument, error)

var referenceBackupHandlers = map[string]referenceBackupHandler{
	"game.data.describe":       (*referenceProvider).describeData,
	"game.backup.prepare":      (*referenceProvider).prepareBackup,
	"game.backup.capture":      (*referenceProvider).captureBackup,
	"game.backup.validate":     (*referenceProvider).validateBackup,
	"storage.object.put":       (*referenceProvider).putObject,
	"storage.object.get":       (*referenceProvider).getObject,
	"game.compatibility.check": (*referenceProvider).checkCompatibility,
	"game.restore":             (*referenceProvider).restoreWorld,
	"game.restore.inspect":     (*referenceProvider).inspectRestore,
}

func (p *referenceProvider) observeRequest(ctx context.Context, request adapter.InvokeRequest, input referenceDocument, now string) (referenceDocument, error) {
	if handler, ok := referenceBackupHandlers[request.Params.Capability]; ok {
		return handler(p, request.Params.RequestContext, input, now)
	}
	return p.observe(ctx, request.Params.Capability, input, now)
}

func (p *referenceProvider) describeData(_ adapter.RequestContext, input referenceDocument, now string) (referenceDocument, error) {
	paths := []string{"world"}
	if p.world != "" {
		paths = PaperWorldRoots()
	}
	return referenceDocument{"target": input["target"], "release_id": input["release_id"], "observed_at": now,
		"data_sets": []referenceDocument{{"data_set_id": referenceBackupDataSet, "relative_paths": paths,
			"required": true, "supported_consistency_modes": []string{"offline"}}}}, nil
}

func (p *referenceProvider) prepareBackup(_ adapter.RequestContext, input referenceDocument, now string) (referenceDocument, error) {
	if err := p.requireStoppedUnit(); err != nil {
		return nil, err
	}
	output := maps.Clone(input)
	output["outcome"], output["preparation_id"], output["observed_at"] = "prepared", "offline-preparation", now
	output["consistency_evidence"] = "scripted unit stopped"
	return output, nil
}

func (p *referenceProvider) requireStoppedUnit() error {
	var unit referenceUnitState
	if err := referenceReadJSON(p.unitPath(), &unit); err != nil {
		return err
	}
	if unit.State != "stopped" {
		return fmt.Errorf("offline backup requires a stopped unit, current state %q", unit.State)
	}
	return nil
}

func (p *referenceProvider) captureBackup(ctx adapter.RequestContext, input referenceDocument, now string) (referenceDocument, error) {
	data := []byte(p.fixtureWorld())
	// Close the sink normally but falsely report the original size and digest.
	if referenceFileExists(p.directory, referenceShortCapture) {
		data = data[:len(data)-1]
	}
	if err := writeReferenceStream(ctx, data); err != nil {
		return nil, err
	}
	output := maps.Clone(input)
	output["outcome"], output["stream_completed"], output["observed_at"] = "captured", true, now
	output["size_bytes"], output["checksum"] = len(p.fixtureWorld()), p.referenceBackupChecksum()
	return output, nil
}

// Only the two-backup tests opt into a second slot. Reusing the first
// key must still hit the original object so an overwrite cannot go unnoticed.
func (p *referenceProvider) objectDirectory(ref referenceDocument) (string, error) {
	if !referenceFileExists(p.directory, referenceSecondObject) {
		return p.directory, nil
	}
	var first referenceDocument
	if err := referenceReadJSON(filepath.Join(p.directory, referenceStoredRefFile), &first); err != nil {
		return "", err
	}
	if ref["key"] == first["key"] {
		return p.directory, nil
	}
	return filepath.Join(p.directory, referenceSecondObject), nil
}

func (p *referenceProvider) putObject(ctx adapter.RequestContext, input referenceDocument, now string) (referenceDocument, error) {
	data, err := readReferenceStream(ctx)
	if err != nil {
		return nil, err
	}
	target, _ := input["target"].(map[string]any)
	dir, err := p.objectDirectory(target)
	if err != nil {
		return nil, err
	}
	// The adapter received the entire stream. Simulate storage persisting
	// only a prefix, without issuing a completed version for those bytes.
	partial := referenceFileExists(dir, referencePartialPut)
	if partial {
		data = data[:len(data)/2]
	}
	if err := os.WriteFile(filepath.Join(dir, referenceStoredObjectFile), data, 0o600); err != nil {
		return nil, err
	}
	if partial {
		return referenceDocument{"target": target, "upload_state": "unknown", "observed_at": now}, nil
	}
	object := maps.Clone(target)
	object["version_id"] = referenceBackupVersion
	if err := referenceWriteJSON(filepath.Join(dir, referenceStoredRefFile), object); err != nil {
		return nil, err
	}
	return referenceDocument{"target": target, "object_ref": object, "upload_state": "uploaded",
		"bytes_received": len(data), "observed_at": now}, nil
}

// getObject returns the stored bytes. In corrupt mode it flips one bit but
// still claims the stored checksum, so only the controller's own
// verification of the readback stream can refuse it.
func (p *referenceProvider) getObject(ctx adapter.RequestContext, input referenceDocument, now string) (referenceDocument, error) {
	ref, _ := input["object_ref"].(referenceDocument)
	dir, err := p.objectDirectory(ref)
	if err != nil {
		return nil, err
	}
	var stored any
	if err := referenceReadJSON(filepath.Join(dir, referenceStoredRefFile), &stored); err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(input["object_ref"], stored) {
		return nil, fmt.Errorf("readback requested %v, not the stored object version", input["object_ref"])
	}
	data, err := os.ReadFile(filepath.Join(dir, referenceStoredObjectFile))
	if err != nil {
		return nil, err
	}
	if referenceFileExists(p.directory, referenceCorruptReadback) {
		data[0] ^= 1
	}
	if err := writeReferenceStream(ctx, data); err != nil {
		return nil, err
	}
	return referenceDocument{"object_ref": input["object_ref"], "transfer_state": "complete", "bytes_sent": len(data),
		"computed_checksum": p.referenceBackupChecksum(), "observed_at": now}, nil
}

func (p *referenceProvider) validateBackup(ctx adapter.RequestContext, input referenceDocument, now string) (referenceDocument, error) {
	data, err := readReferenceStream(ctx)
	if err != nil {
		return nil, err
	}
	if string(data) != p.fixtureWorld() {
		return nil, errors.New("game validation did not receive the exact readback bytes")
	}
	manifest, _ := input["manifest"].(map[string]any)
	return referenceDocument{"backup_id": input["backup_id"], "environment_id": input["environment_id"],
		"data_generation_id": manifest["data_generation_id"], "validation_result": "valid", "observed_at": now,
		"check_results": []referenceDocument{{"check_id": referenceBackupCheck, "check_version": "1", "result": "pass", "observed_at": now}}}, nil
}

func writeReferenceStream(ctx adapter.RequestContext, data []byte) error {
	if len(ctx.StreamTransfers) != 1 {
		return fmt.Errorf("expected one destination stream, got %d", len(ctx.StreamTransfers))
	}
	sink, err := ctx.CreateStream(ctx.StreamTransfers[0].TransferID)
	if err != nil {
		return err
	}
	_, writeErr := sink.Write(data)
	return errors.Join(writeErr, sink.Close())
}

func readReferenceStream(ctx adapter.RequestContext) ([]byte, error) {
	if len(ctx.StreamTransfers) != 1 {
		return nil, fmt.Errorf("expected one source stream, got %d", len(ctx.StreamTransfers))
	}
	source, err := ctx.OpenStream(ctx.StreamTransfers[0].TransferID)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(source)
	return data, errors.Join(err, source.Close())
}

func (p *referenceProvider) referenceBackupChecksum() referenceDocument {
	digest := sha256.Sum256([]byte(p.fixtureWorld()))
	return referenceDocument{"algorithm": "sha256", "digest": hex.EncodeToString(digest[:])}
}
