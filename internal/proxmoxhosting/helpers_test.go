package proxmoxhosting

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/proxmoxapi"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const (
	testAdapterID = "hosting.proxmox-staging"
	testEnv       = "staging"
	testTokenRef  = "systemd-credential://proxmox-api-token"
	testToken     = "gsc@pve!controller=00000000-0000-0000-0000-000000000000"
	startUPID     = "UPID:pve01:00001A2B:0012D687:5F8A1B2C:qmstart:101:gsc@pve!controller:"
	stopUPID      = "UPID:pve01:00001A2C:0012D688:5F8A1B2D:qmshutdown:101:gsc@pve!controller:"

	statusPath = "GET /api2/json/nodes/pve01/qemu/101/status/current"
	startPath  = "POST /api2/json/nodes/pve01/qemu/101/status/start"
	stopPath   = "POST /api2/json/nodes/pve01/qemu/101/status/shutdown"
	startTask  = "GET /api2/json/nodes/pve01/tasks/" + startUPID + "/status"
	stopTask   = "GET /api2/json/nodes/pve01/tasks/" + stopUPID + "/status"
	tasksPath  = "GET /api2/json/nodes/pve01/tasks"
)

var testClock = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// reply is one scripted HTTP answer. A zero status drops the connection
// after the request arrived, which is how a reply gets lost.
type reply struct {
	status int
	body   string
}

func ok(body string) reply { return reply{http.StatusOK, body} }

func guestReply(status, qmp string) reply {
	return ok(fmt.Sprintf(`{"data":{"vmid":101,"name":"paper-staging","status":%q,"qmpstatus":%q}}`, status, qmp))
}

func taskReply(upid, id, status, exit string) reply {
	return ok(fmt.Sprintf(`{"data":{"upid":%q,"node":"pve01","type":"task","id":%q,"status":%q,"exitstatus":%q}}`, upid, id, status, exit))
}

var (
	lost    = reply{}
	stopped = guestReply("stopped", "stopped")
	running = guestReply("running", "running")
)

// proxmox is a scripted HTTPS endpoint behind the real API client. Each
// route answers in order and repeats its last reply.
type proxmox struct {
	mu     sync.Mutex
	script map[string][]reply
	calls  []string
	// onFinish becomes the guest's status once a scripted task has finished.
	onFinish *reply
	// onRequest, if set, sees each route before it is answered.
	onRequest func(route string)
	bodies    map[string]string
	auth      map[string]bool
}

func (p *proxmox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	next := p.next(r)
	if next.status == 0 {
		panic(http.ErrAbortHandler)
	}
	w.WriteHeader(next.status)
	_, _ = io.WriteString(w, next.body) // A failed write shows up as a client error.
}

func (p *proxmox) next(r *http.Request) reply {
	body, _ := io.ReadAll(r.Body) // An unreadable body fails the body assertion.
	p.mu.Lock()
	defer p.mu.Unlock()
	route := r.Method + " " + r.URL.Path
	if p.onRequest != nil {
		p.onRequest(route)
	}
	p.calls = append(p.calls, route)
	p.bodies[route] = string(body)
	p.auth[r.Header.Get("Authorization")] = true
	replies := p.script[route]
	if len(replies) == 0 {
		return reply{http.StatusTeapot, "unscripted route"}
	}
	if len(replies) > 1 {
		p.script[route] = replies[1:]
	}
	if p.onFinish != nil && replies[0] == finished(startUPID) {
		p.script[statusPath] = []reply{*p.onFinish}
	}
	return replies[0]
}

func (p *proxmox) set(route string, replies ...reply) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.script[route] = replies
}

// takeCalls returns the routes requested since the last takeCalls.
func (p *proxmox) takeCalls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	calls := p.calls
	p.calls = nil
	return calls
}

type testCredentials struct {
	token    string
	err      error
	afterUse error
}

func (c testCredentials) WithCredential(reference string, use func([]byte) error) error {
	if c.err != nil {
		return c.err
	}
	if reference != testTokenRef {
		return errors.New("unexpected credential reference " + reference)
	}
	return errors.Join(use([]byte(cmp.Or(c.token, testToken)+"\n")), c.afterUse)
}

type fixture struct {
	proxmox  *proxmox
	adapter  *Adapter
	registry *adapter.Registry
	store    *store.BoltStore
	faults   *storeFaults
	path     string
	start    func(*testing.T)
	now      time.Time
}

func testConfig() Config {
	return Config{
		AdapterID: testAdapterID, EnvironmentID: testEnv, APITokenRef: testTokenRef,
		Node: "pve01", VMID: 101, VMName: "paper-staging",
		ShutdownTimeout: 75 * time.Second, TaskWait: 5 * time.Second, PollInterval: time.Millisecond,
	}
}

// lookOnce makes each call that waits for a task read it once: the wait ends
// before the next poll. That one read must fit in the wait even on a busy
// computer. If it does not, the adapter asks the task list instead.
func (f *fixture) lookOnce() {
	f.adapter.config.TaskWait, f.adapter.config.PollInterval = time.Second, time.Minute
}

func inputFor(id string) string {
	encoded, err := json.Marshal(map[string]externalRef{"instance_ref": {testAdapterID, testEnv, "instance", id}})
	if err != nil {
		panic(err) // A struct of strings always encodes.
	}
	return string(encoded)
}

func request(capability, input string) adapter.InvokeRequest {
	return adapter.InvokeRequest{
		JSONRPC: "2.0", ID: "request-1", Method: "adapter.invoke",
		Params: adapter.InvokeParams{
			ProtocolVersion: "1.0.0", Capability: capability, Input: json.RawMessage(input),
			RequestContext: adapter.RequestContext{
				RequestID: "request-1", CorrelationID: "correlation-1", EnvironmentID: testEnv,
				OperationID: "operation-1", StepID: "step-1", IdempotencyKey: "key-1",
				Deadline:   time.Now().Add(time.Minute).UTC(),
				SecretRefs: []adapter.SecretReference{{SecretRef: testTokenRef, Purpose: "Proxmox power control"}},
			},
		},
	}
}

func (f *fixture) invoke(capability string) (adapter.InvokeResponse, error) {
	return f.registry.Invoke(context.Background(), testAdapterID, request(capability, inputFor("pve01/101")))
}

// wantPower is the expected result of a start or stop.
type wantPower struct {
	outcome    adapter.Outcome
	state      string
	upid       string
	diagnostic string
	calls      []string
}

// pending returns the task reference and diagnostics expected in an output.
func (w wantPower) pending() (reference *externalRef, diagnostics []string) {
	if w.upid != "" {
		reference = &externalRef{testAdapterID, testEnv, "task", w.upid}
	}
	if w.diagnostic != "" {
		diagnostics = []string{w.diagnostic}
	}
	return reference, diagnostics
}

func (f *fixture) checkPower(t *testing.T, name, capability string, want wantPower) {
	t.Helper()
	response, err := f.invoke(capability)
	if err != nil {
		t.Fatalf("%s: error = %v", name, err)
	}
	var got powerOutput
	if err := json.Unmarshal(response.Result.Output, &got); err != nil {
		t.Fatal(err)
	}
	wanted := powerOutput{InstanceRef: externalRef{testAdapterID, testEnv, "instance", "pve01/101"},
		Outcome: want.outcome, State: want.state, ObservedAt: f.now.Format(time.RFC3339)}
	wanted.ProviderOperationRef, wanted.SafeDiagnostics = want.pending()
	if !reflect.DeepEqual(got, wanted) || response.Result.Outcome != want.outcome {
		t.Fatalf("%s: outcome = %s, output = %+v, want %+v", name, response.Result.Outcome, got, wanted)
	}
	f.checkEnvelopeRef(t, name, response, wanted.ProviderOperationRef)
	f.checkCalls(t, name, want.calls...)
}

func (f *fixture) checkEnvelopeRef(t *testing.T, name string, response adapter.InvokeResponse, want *externalRef) {
	t.Helper()
	var got *externalRef
	if raw := response.Result.ExternalOperationRef; len(raw) > 0 {
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: envelope reference = %+v, want %+v", name, got, want)
	}
}

func (f *fixture) checkCalls(t *testing.T, name string, want ...string) {
	t.Helper()
	if got := f.proxmox.takeCalls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: requests = %q, want %q", name, got, want)
	}
}

func (f *fixture) checkError(t *testing.T, name, capability, message string, calls ...string) {
	t.Helper()
	_, err := f.invoke(capability)
	if err == nil || err.Error() != message {
		t.Fatalf("%s: error = %v, want %q", name, err, message)
	}
	f.checkCalls(t, name, calls...)
}

func (f *fixture) checkInspect(t *testing.T, name, state string) {
	t.Helper()
	f.checkPendingInspect(t, name, wantPower{state: state, calls: []string{statusPath}})
}

// checkPendingInspect also expects the pending request inspect reports.
func (f *fixture) checkPendingInspect(t *testing.T, name string, expected wantPower) {
	t.Helper()
	response, err := f.invoke(capabilityInspect)
	if err != nil {
		t.Fatalf("%s: error = %v", name, err)
	}
	var got inspectOutput
	if err := json.Unmarshal(response.Result.Output, &got); err != nil {
		t.Fatal(err)
	}
	want := inspectOutput{InstanceRef: externalRef{testAdapterID, testEnv, "instance", "pve01/101"}, State: expected.state, ObservedAt: f.now.Format(time.RFC3339)}
	want.ProviderOperationRef, want.SafeDiagnostics = expected.pending()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: output = %+v, want %+v", name, got, want)
	}
	f.checkCalls(t, name, expected.calls...)
}

// storeFaults fails chosen writes of the real store, as if the process ended
// or the disk filled up at that point.
type storeFaults struct {
	*store.BoltStore
	begin, record, settle error
	// beginSaved and recordSaved fail a write that did reach the disk.
	beginSaved, recordSaved error
}

func (s *storeFaults) BeginInstancePower(intent store.InstancePowerIntent, after uint64) (store.InstancePowerRecord, error) {
	if s.begin != nil {
		return store.InstancePowerRecord{}, s.begin
	}
	record, err := s.BoltStore.BeginInstancePower(intent, after)
	if s.beginSaved != nil {
		return store.InstancePowerRecord{}, s.beginSaved
	}
	return record, err
}

func (s *storeFaults) RecordInstancePowerTask(current store.InstancePowerRecord, taskID string) (store.InstancePowerRecord, error) {
	if s.record != nil {
		return store.InstancePowerRecord{}, s.record
	}
	record, err := s.BoltStore.RecordInstancePowerTask(current, taskID)
	if s.recordSaved != nil {
		return store.InstancePowerRecord{}, s.recordSaved
	}
	return record, err
}

func (s *storeFaults) SettleInstancePower(current store.InstancePowerRecord, reason string) (store.InstancePowerRecord, error) {
	if s.settle != nil {
		return store.InstancePowerRecord{}, s.settle
	}
	return s.BoltStore.SettleInstancePower(current, reason)
}

// newFixture starts a scripted Proxmox host and the first controller process.
// Unless scripted, the host's task list is empty.
func newFixture(t *testing.T, credentials CredentialResolver, script map[string][]reply) *fixture {
	t.Helper()
	if _, scripted := script[tasksPath]; !scripted {
		script[tasksPath] = []reply{taskListReply()}
	}
	f := &fixture{now: testClock, path: filepath.Join(t.TempDir(), "state.db"),
		proxmox: &proxmox{script: script, bodies: map[string]string{}, auth: map[string]bool{}}}
	server := httptest.NewTLSServer(f.proxmox)
	t.Cleanup(server.Close)
	client, err := proxmoxapi.NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	f.start = func(t *testing.T) { f.open(t, testConfig(), credentials, client) }
	f.start(t)
	t.Cleanup(func() { _ = f.store.Close() }) // The test is over; only Windows needs the file closed.
	return f
}

// open opens the state database and registers a new adapter on it in the
// schema-validating registry, so every output is checked against the protocol
// schemas.
func (f *fixture) open(t *testing.T, config Config, credentials CredentialResolver, client *proxmoxapi.Client) {
	t.Helper()
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	if f.store, err = store.OpenBolt(f.path); err != nil {
		t.Fatal(err)
	}
	f.faults = &storeFaults{BoltStore: f.store}
	if f.registry, err = adapter.NewRegistry(schemas); err != nil {
		t.Fatal(err)
	}
	if f.adapter, err = New(config, schemas.ProtocolVersion(), credentials, client, f.faults); err != nil {
		t.Fatal(err)
	}
	f.adapter.now = func() time.Time { return f.now }
	if err := f.registry.Register(f.adapter); err != nil {
		t.Fatal(err)
	}
}

// restart ends the controller process and starts another one on the same
// database. Only what was saved survives.
func (f *fixture) restart(t *testing.T) {
	t.Helper()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	f.start(t)
}

// listed is one entry of Proxmox's task list; a running task has no end time.
func listed(upid string, running bool) string {
	if running {
		return fmt.Sprintf(`{"upid":%q,"status":"RUNNING"}`, upid)
	}
	return fmt.Sprintf(`{"upid":%q,"endtime":1767000000,"status":"OK"}`, upid)
}

func taskListReply(entries ...string) reply {
	return ok(`{"data":[` + strings.Join(entries, ",") + `]}`)
}
