package adapterprocess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
)

const (
	relaunchPlanEnv      = "GSC_TEST_RELAUNCH_PLAN"
	relaunchDirectoryEnv = "GSC_TEST_RELAUNCH_DIRECTORY"
	relaunchLeakEnv      = "GSC_TEST_RELAUNCH_LEAK" // set in the controller only
	stderrSecret         = "stderr-secret"
)

// TestHelperRelaunchedAdapter is not a real test. Each launch records itself
// and follows the plan entry of that launch; the last entry repeats.
func TestHelperRelaunchedAdapter(t *testing.T) {
	plan := os.Getenv(relaunchPlanEnv)
	if plan == "" {
		return
	}
	directory := os.Getenv(relaunchDirectoryEnv)
	if plan == "linger" {
		lingerUntilReleased(directory)
	}
	appendRelaunchLine(t, directory, "launches", "launch")
	if os.Getenv(relaunchLeakEnv) != "" {
		os.Exit(9)
	}
	modes := strings.Split(plan, ",")
	launch := len(readRelaunchLines(t, directory, "launches"))
	mode := modes[min(launch, len(modes))-1]
	schemas := loadSchemas(t)
	impl := relaunchedAdapter{scriptedFake(t, schemas.ProtocolVersion(), 0), directory, mode}
	switch mode {
	case "exit-at-start":
		fmt.Fprintln(os.Stderr, stderrSecret)
		os.Exit(3)
	case "hang-at-start":
		time.Sleep(2 * time.Minute) // select{} would exit: Go reports it as a deadlock
	case "orphan":
		startLingeringOrphan(t, directory)
	}
	if err := Serve(context.Background(), impl, os.Stdin, os.Stdout, ServeOptions{Schemas: schemas}); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

type relaunchedAdapter struct {
	*fakeadapter.Scripted
	directory, mode string
}

// descriptorChanges are the plan entries that report another descriptor.
var descriptorChanges = map[string]func(*adapter.Descriptor){
	"other-identity":   func(d *adapter.Descriptor) { d.AdapterID = "hosting.other" },
	"other-category":   func(d *adapter.Descriptor) { d.Category = adapter.CategoryExecution },
	"other-version":    func(d *adapter.Descriptor) { d.ImplementationVersion = "test-2" },
	"other-contract":   func(d *adapter.Descriptor) { d.ContractVersions = []string{"1", "2"} },
	"other-permission": func(d *adapter.Descriptor) { d.RequiredPermissions = []string{"hosting:write"} },
	"other-mutating":   func(d *adapter.Descriptor) { d.Capabilities[0].Mutating = false },
	"other-schema": func(d *adapter.Descriptor) {
		d.Capabilities[0].OutputSchemaURI = "urn:gameserver-controller:1.0.0:hosting:instance-inspect-output"
	},
	"extra-capability": func(d *adapter.Descriptor) {
		extra := d.Capabilities[0]
		extra.Name = "hosting.fake.extra"
		d.Capabilities = append(d.Capabilities, extra)
	},
}

// wideDescriptors are the plan entries that report lists of several entries.
var wideDescriptors = map[string]func(*adapter.Descriptor){
	"wide": func(*adapter.Descriptor) {},
	"wide-reordered": func(d *adapter.Descriptor) {
		slices.Reverse(d.ProtocolVersions)
		slices.Reverse(d.ContractVersions)
		slices.Reverse(d.RequiredPermissions)
		slices.Reverse(d.Capabilities)
		slices.Reverse(d.Capabilities[0].RequiredPermissions)
	},
	"wide-duplicate": func(d *adapter.Descriptor) { d.Capabilities = append(d.Capabilities, d.Capabilities[0]) },
	"wide-changed":   func(d *adapter.Descriptor) { d.RequiredPermissions[0] = "hosting:other" },
}

// widenDescriptor gives every list whose order is not significant several
// entries. The last capability has several permissions of its own.
func widenDescriptor(d *adapter.Descriptor) {
	second := d.Capabilities[0]
	second.Name = "hosting.fake.second"
	second.RequiredPermissions = []string{"hosting:read", "hosting:write"}
	d.Capabilities = append(d.Capabilities, second)
	d.ProtocolVersions = append(d.ProtocolVersions, "0.0.1-draft")
	d.ContractVersions = []string{"1", "2"}
	d.RequiredPermissions = []string{"hosting:read", "hosting:write"}
}

func (a relaunchedAdapter) Descriptor() adapter.Descriptor {
	descriptor := a.Scripted.Descriptor()
	if a.mode == "refuse-protocol" {
		descriptor.ProtocolVersions = []string{"0.0.1-draft"}
	}
	if change := descriptorChanges[a.mode]; change != nil {
		change(&descriptor)
	}
	if change := wideDescriptors[a.mode]; change != nil {
		widenDescriptor(&descriptor)
		change(&descriptor)
	}
	return descriptor
}

func (a relaunchedAdapter) Invoke(_ context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	if err := appendRelaunchFile(a.directory, "calls", request.ID); err != nil {
		return adapter.InvokeResponse{}, err
	}
	if a.mode == "crash" {
		fmt.Fprintln(os.Stderr, stderrSecret)
		os.Exit(3)
	}
	if request.ID == "slow" {
		waitForRelaunchFile(a.directory, "finish-slow")
	}
	return adapter.InvokeResponse{JSONRPC: "2.0", ID: request.ID, Result: adapter.InvokeResult{Outcome: adapter.OutcomeCompleted,
		Output: json.RawMessage(instanceRef), ObservedAt: time.Now().UTC()}}, nil
}

// startLingeringOrphan leaves a process behind that holds this child's stdout
// and stderr open until the test removes the hold file.
func startLingeringOrphan(t *testing.T, directory string) {
	t.Helper()
	appendRelaunchLine(t, directory, "hold", "held")
	orphan := exec.Command(os.Args[0], "-test.run=^TestHelperRelaunchedAdapter$")
	orphan.Env = []string{relaunchPlanEnv + "=linger", relaunchDirectoryEnv + "=" + directory}
	orphan.Stdout, orphan.Stderr = os.Stdout, os.Stderr
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
}

// waitForRelaunchFile returns once the test creates name, or after two minutes.
func waitForRelaunchFile(directory, name string) {
	for range 6000 {
		if _, err := os.Stat(filepath.Join(directory, name)); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func lingerUntilReleased(directory string) {
	for range 1500 {
		if _, err := os.Stat(filepath.Join(directory, "hold")); err != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	os.Exit(0)
}

func appendRelaunchLine(t *testing.T, directory, name, line string) {
	t.Helper()
	if err := appendRelaunchFile(directory, name, line); err != nil {
		t.Fatal(err)
	}
}

func appendRelaunchFile(directory, name, line string) error {
	file, err := os.OpenFile(filepath.Join(directory, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(file, line)
	return errors.Join(err, file.Close())
}

func readRelaunchLines(t *testing.T, directory, name string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(directory, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Fields(string(data))
}

// relaunchFixture is a started process whose child follows a plan and whose
// backoff clock moves only when a test advances it.
type relaunchFixture struct {
	process   *Process
	registry  *adapter.Registry
	directory string
	clock     time.Time
}

func startRelaunchFixture(t *testing.T, plan string) *relaunchFixture {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	schemas, directory := loadSchemas(t), t.TempDir()
	process, err := Start(t.Context(), schemas, Config{Path: executable, Args: []string{"-test.run=^TestHelperRelaunchedAdapter$"},
		Env:          []string{relaunchPlanEnv + "=" + plan, relaunchDirectoryEnv + "=" + directory},
		ControllerID: "test.controller", ControllerVersion: "0.0.1", StopTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	f := &relaunchFixture{process: process, directory: directory, clock: time.Now()}
	process.now = func() time.Time { return f.clock }
	process.readySince = f.clock
	t.Cleanup(func() { _ = process.Close() })
	registry, err := adapter.NewRegistry(schemas)
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(process); err != nil {
		t.Fatal(err)
	}
	f.registry = registry
	return f
}

func (f *relaunchFixture) invoke(ctx context.Context, id string) error {
	request := invokeRequest(f.registry.ProtocolVersion(), time.Now().Add(time.Minute))
	request.ID, request.Params.RequestContext.RequestID = id, id
	_, err := f.registry.Invoke(ctx, "hosting.fake", request)
	return err
}

// killChild ends the child from outside and waits until it is gone.
func (f *relaunchFixture) killChild(t *testing.T) {
	t.Helper()
	current := f.process.current.Load()
	if err := current.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	awaitChildExit(t, current)
}

func awaitChildExit(t *testing.T, current *child) {
	t.Helper()
	select {
	case <-current.exited:
	case <-time.After(15 * time.Second):
		t.Fatal("the child process did not exit")
	}
}

func (f *relaunchFixture) awaitLaunches(t *testing.T, want int) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); len(readRelaunchLines(t, f.directory, "launches")) < want; {
		if time.Now().After(deadline) {
			t.Fatalf("launch %d did not happen", want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *relaunchFixture) assertLaunches(t *testing.T, want int) {
	t.Helper()
	if got := len(readRelaunchLines(t, f.directory, "launches")); got != want {
		t.Fatalf("adapter was launched %d times, want %d", got, want)
	}
}

func (f *relaunchFixture) awaitCall(t *testing.T, id string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !slices.Contains(readRelaunchLines(t, f.directory, "calls"), id); {
		if time.Now().After(deadline) {
			t.Fatalf("call %q did not reach the adapter", id)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *relaunchFixture) assertCalls(t *testing.T, want string) {
	t.Helper()
	if got := strings.Join(readRelaunchLines(t, f.directory, "calls"), " "); got != want {
		t.Fatalf("adapter received calls %q, want %q", got, want)
	}
}

func assertRelaunchError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("call = %v, want %q", err, want)
	}
	if !errors.Is(err, ErrProcessFailed) {
		t.Fatalf("call = %v, want an ErrProcessFailed", err)
	}
}
