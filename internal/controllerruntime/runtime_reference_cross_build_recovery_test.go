package controllerruntime

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	crossBuildTestEnv             = "GSC_TEST_CROSS_PROTOCOL_BUILDS"
	crossBuildExpectedProtocolEnv = "GSC_TEST_EXPECTED_EMBEDDED_PROTOCOL"
	// This test package has the candidate's schemas under a distinct namespace.
	// It models a package-version change without claiming historical compatibility.
	crossBuildPriorProtocol = "0.20.99-draft"
)

func TestReferenceControllerSuspendsInterruptedCreateAcrossProtocolBuilds(t *testing.T) {
	if os.Getenv(crossBuildTestEnv) != "1" {
		t.Skip("cross-build recovery runs in the dedicated native CI step")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	priorBinary := buildReferenceControllerWithAlternatePackage(t, ctx)
	if runtime.GOOS == "windows" {
		t.Skip("alternate embedded package verified; the recovery fixture requires Unix process file modes")
	}
	f := prepareReferenceFixture(t)
	old := f
	old.executable = priorBinary
	old.load(t, old.configText(t, true))
	operationID, providerKey := interruptReferenceController(t, ctx, old)
	assertReferenceInterruptedCreate(t, old.dir, operationID, providerKey)
	before := readCrossBuildOperation(t, old.dir, operationID)
	if before.ProtocolVersion != crossBuildPriorProtocol {
		t.Fatalf("the prior build accepted protocol %q, want %q", before.ProtocolVersion, crossBuildPriorProtocol)
	}

	controller := f.open(t, false)
	cleanupReferenceController(t, controller)
	if controller.Schemas.ProtocolVersion() == before.ProtocolVersion {
		t.Fatal("restart loaded the same protocol package as the interrupted controller")
	}
	recovered := assertReferenceRecoveredCreate(t, controller, operationID)
	assertCrossBuildCreateIntent(t, before, recovered)

	controller.StartRunner(ctx, nil)
	suspended := waitReferenceOperationState(t, ctx, controller, operationID, protocolstate.OperationNeedsOperator)
	assertRecordedProtocolSuspension(t, recovered, suspended)
	assertReferenceLock(t, controller.Store, operationID)
	assertReferenceUnknownCapacity(t, controller.Store, operationID, providerKey)
	assertReferenceNoRestartDispatch(t, f.dir, providerKey)
}

func assertCrossBuildCreateIntent(t *testing.T, before, recovered store.OperationRecord) {
	t.Helper()
	assertReferenceUpgradeIdentity(t, before, recovered)
	originalStep := referenceStep(t, before, "create-instance")
	recoveredStep := referenceStep(t, recovered, "create-instance")
	if originalStep.AdapterID != recoveredStep.AdapterID || originalStep.CapabilityVersion != recoveredStep.CapabilityVersion ||
		!reflect.DeepEqual(originalStep.ResolvedInput, recoveredStep.ResolvedInput) {
		t.Fatal("recovery changed the adapter, recorded capability version, or provider request")
	}
}

func readCrossBuildOperation(t *testing.T, directory, operationID string) store.OperationRecord {
	t.Helper()
	durable, err := store.OpenBolt(filepath.Join(directory, "state", "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := durable.Close(); err != nil {
			t.Error(err)
		}
	}()
	operation, err := durable.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	return operation.Record
}

func buildReferenceControllerWithAlternatePackage(t *testing.T, ctx context.Context) string {
	t.Helper()
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	if schemas.ProtocolVersion() == crossBuildPriorProtocol {
		t.Fatal("cross-build fixture protocol collides with the current bundle")
	}
	dir := t.TempDir()
	overlay := writeCrossBuildSchemaOverlay(t, dir, schemas.ProtocolVersion())
	binary := filepath.Join(dir, "controller-fixture.test")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.CommandContext(ctx, "go", "test", "-c", "-overlay", overlay, "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile controller with alternate embedded package: %v\n%s", err, output)
	}
	check := exec.CommandContext(ctx, binary, "-test.run=^TestHelperCrossBuildProtocolIdentity$")
	check.Env = append(os.Environ(), crossBuildExpectedProtocolEnv+"="+crossBuildPriorProtocol)
	if output, err := check.CombinedOutput(); err != nil {
		t.Fatalf("verify alternate embedded package: %v\n%s", err, output)
	}
	t.Logf("two embedded packages verified: candidate %s, alternate %s", schemas.ProtocolVersion(), crossBuildPriorProtocol)
	return binary
}

func writeCrossBuildSchemaOverlay(t *testing.T, dir, current string) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", "protocol", "schemas"))
	if err != nil {
		t.Fatal(err)
	}
	replacements := make(map[string]string)
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".json" {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		file := filepath.Join(dir, "schema-"+strconv.Itoa(len(replacements)))
		if err := os.WriteFile(file, []byte(strings.ReplaceAll(string(content), current, crossBuildPriorProtocol)), 0o600); err != nil {
			return err
		}
		replacements[path] = file
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]map[string]string{"Replace": replacements})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHelperCrossBuildProtocolIdentity(t *testing.T) {
	expected := os.Getenv(crossBuildExpectedProtocolEnv)
	if expected == "" {
		return
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	if schemas.ProtocolVersion() != expected {
		t.Fatalf("controller embedded protocol %q, want %q", schemas.ProtocolVersion(), expected)
	}
}
