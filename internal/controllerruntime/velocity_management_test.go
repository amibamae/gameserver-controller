package controllerruntime_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	platform "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

const serverPath = "/v1/servers/" + runtime.ManagementReferenceServer
const operationPath = "/v1/operations/"

// Drop the first accepted response at the socket, then hold the first poll
// until both live waiters and the replacement connection have joined.
type provisionGate struct {
	next                http.Handler
	hold                chan struct{}
	notified            chan string
	release             func()
	loseReply           bool
	mu                  sync.Mutex
	body, key, location string
	posts, status       int
}

func newGate(t *testing.T, next http.Handler, body string, lose bool) *provisionGate {
	g := &provisionGate{next: next, body: body, hold: make(chan struct{}), notified: make(chan string, 1), loseReply: lose}
	g.release = sync.OnceFunc(func() { close(g.hold) })
	t.Cleanup(g.release)
	if !lose {
		g.release()
	}
	return g
}

func (g *provisionGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		g.submit(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, operationPath) {
		select {
		case <-g.hold:
		case <-r.Context().Done():
			return
		}
	}
	g.next.ServeHTTP(w, r)
}

func (g *provisionGate) submit(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.posts++
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	key := r.Header.Get("Idempotency-Key")
	validKey := key != "" && (g.posts == 1 || key == g.key)
	if err != nil || string(data) != g.body || !validKey || r.URL.Path != serverPath+"/operations" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	g.key = key
	r.Body = io.NopCloser(bytes.NewReader(data))
	out := httptest.NewRecorder()
	g.next.ServeHTTP(out, r)
	g.status = out.Code
	if out.Code == http.StatusAccepted {
		path := out.Header().Get("Location")
		if g.posts > 1 && path != g.location {
			w.WriteHeader(http.StatusConflict)
			return
		}
		g.location = path
		if g.loseReply && g.posts == 1 {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Location", path)
		select {
		case g.notified <- strings.TrimPrefix(path, operationPath):
		default:
		}
	}
	w.WriteHeader(out.Code)
	_, _ = w.Write(out.Body.Bytes())
}

func (g *provisionGate) accepted(t *testing.T) string {
	t.Helper()
	select {
	case id := <-g.notified:
		return id
	case <-time.After(6 * time.Second):
		t.Fatal("no replayed 202 Location")
	}
	return ""
}

func (g *provisionGate) check(t *testing.T, want, status int) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.status != status {
		t.Fatalf("expected HTTP %d, got %d", status, g.status)
	}
	if g.posts != want {
		t.Fatalf("got %d POSTs, want %d including any replay", g.posts, want)
	}
}

const scriptedID = "op-scripted-01"

// This double tests proxy behavior on hosts without Unix process adapters.
// It intentionally supplies no evidence of controller, VM or restore behavior.
func scriptedManagement(body, mode string) http.Handler {
	mux := http.NewServeMux()
	target := map[string]any{"environment_id": "staging", "server_id": runtime.ManagementReferenceServer}
	var ready bool
	var readyReads int
	var mu sync.Mutex
	mux.HandleFunc("GET "+serverPath, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		state, generation, last := "destroyed", "previous", "stale"
		if ready || mode == "unownedReady" {
			state, generation, last = "ready", "restored", scriptedID
		}
		if mode == "stale" {
			last = "old-operation"
		}
		instance := replacementVM()
		if ready {
			readyReads++
			if mode == "serverChanged" && readyReads > 1 {
				instance.ExternalID = "vm-reference-3"
			}
		}
		encoded, _ := json.Marshal(instance)
		fmt.Fprintf(w, `{"server_id":"reference-paper","environment_id":"staging","lifecycle_state":%q,"data_generation_id":%q,"data_generation_status":"known","instance_ref":%s,"last_operation_id":%q}`, state, generation, encoded, last)
	})
	mux.HandleFunc("POST "+serverPath+"/operations", func(w http.ResponseWriter, r *http.Request) {
		if mode == "unknown" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.Header().Set("Location", operationPath+scriptedID)
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("GET "+operationPath+scriptedID, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ready = mode != "unready"
		mu.Unlock()
		snapshot := body
		if mode == "mismatch" {
			snapshot = `{"parameters":{"restore_backup_id":"another"}}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"operation_id": scriptedID, "operation_type": "server.provision", "status": "succeeded",
			"target": target, "request_snapshot": json.RawMessage(snapshot), "result": scriptedProvisionResult(mode),
		})
	})
	return mux
}

// Each fixture uses the mode as its selected backup ID. Corrupt only the
// completed result, leaving the request, operation ID and ready view intact.
func scriptedProvisionResult(mode string) map[string]any {
	now := time.Now().UTC()
	instance := replacementVM()
	assertion := map[string]any{
		"server_id": runtime.ManagementReferenceServer, "environment_id": "staging", "instance_ref": instance,
		"observed_at": now.Add(-time.Second), "expires_at": now.Add(time.Minute),
	}
	data := map[string]any{
		"server_id": runtime.ManagementReferenceServer, "environment_id": "staging", "instance_ref": instance,
		"lifecycle_state": "ready", "data_generation_id": "restored", "restored_backup_id": mode, "readiness_assertion": assertion,
	}
	switch mode {
	case "wrongRestore":
		data["restored_backup_id"] = "other"
	case "wrongGeneration":
		data["data_generation_id"] = "previous"
	case "wrongInstance":
		assertion["instance_ref"] = map[string]string{"id": "other"}
	case "expired":
		assertion["expires_at"] = now.Add(-time.Millisecond)
	case "future":
		assertion["observed_at"] = now.Add(time.Minute)
	case "missing":
		delete(data, "readiness_assertion")
	}
	return map[string]any{"operation_type": "server.provision", "operation_data": data}
}

func TestVelocityScriptedManagement(t *testing.T) {
	t.Run("access", checkVelocityAccess)
	t.Run("lostBoth", checkBothLost)
	for _, mode := range []string{"hostname", "command", "alias", "unknown", "unready", "stale", "mismatch", "ping",
		"wrongRestore", "wrongGeneration", "wrongInstance", "expired", "future", "missing", "unownedReady", "unbound", "oldInstance",
		"wrongPort", "wrongKey", "wrongPrivatePin", "swapDuringPing", "serverChanged"} {
		t.Run(mode, func(t *testing.T) {
			body := string(runtime.ManagementReferenceWakeRequest(t, mode))
			pair := mode == "hostname" || mode == "command" || mode == "alias"
			g := newGate(t, scriptedManagement(body, mode), body, pair)
			var private *runtime.PrivateWakeTest
			if pair || mode == "wrongPrivatePin" {
				private = &runtime.PrivateWakeTest{Backup: mode, ScriptedID: scriptedID, WrongPin: mode == "wrongPrivatePin"}
			}
			v := launchVelocity(t, g, rand.Text(), body, mode, private)
			if pair {
				v.checkPair(t, g, mode)
				g.check(t, 2, http.StatusAccepted)
				return
			}
			want := ""
			if mode == "ping" || mode == "swapDuringPing" || mode == "serverChanged" {
				want = "ping"
			}
			v.checkRefusal(t, want)
			if v.other.history() != "Refused" {
				t.Fatal("unexpected contact with unmanaged destination")
			}
			if mode == "unownedReady" {
				g.check(t, 0, 0)
				return
			}
			status := http.StatusAccepted
			if mode == "unknown" {
				status = http.StatusConflict
			}
			g.check(t, 1, status)
		})
	}
}

func checkBothLost(t *testing.T) {
	body := string(runtime.ManagementReferenceWakeRequest(t, "lostBoth"))
	g := newGate(t, scriptedManagement(body, "lostBoth"), body, false)
	var replies int
	var mu sync.Mutex
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			mu.Lock()
			defer mu.Unlock()
			replies++
			if replies <= 2 {
				g.ServeHTTP(httptest.NewRecorder(), r)
				panic(http.ErrAbortHandler)
			}
		}
		g.ServeHTTP(w, r)
	})
	v := launchVelocity(t, handler, rand.Text(), body, "command", nil)
	p := joinProxy(t, v.address, "First", "lobby.test")
	p.command(t, "/gsc server survival")
	p.expect(t, "Could not verify survival.")
	g.check(t, 2, http.StatusAccepted)
	if v.world.history() != "" {
		t.Fatal("client moved without receiving a Location")
	}
	// The gate rejects a changed key, body or operation Location on any subsequent POST.
	p.command(t, "/gsc server survival")
	p.expect(t, "gsc-connected-survival")
	g.check(t, 3, http.StatusAccepted)
}

func checkVelocityAccess(t *testing.T) {
	body := string(runtime.ManagementReferenceWakeRequest(t, "access"))
	g := newGate(t, scriptedManagement(body, "access"), body, true)
	v := launchVelocity(t, g, rand.Text(), body, "command", &runtime.PrivateWakeTest{Backup: "access", ScriptedID: scriptedID})

	denied := joinProxy(t, v.address, "Denied", "lobby.test")
	denied.command(t, "/gsc server survival")
	denied.expect(t, "Wake unavailable.")
	g.check(t, 0, 0)

	first := joinProxy(t, v.address, "First", "survival.test")
	g.accepted(t)
	second := joinProxy(t, v.address, "Second", "lobby.test")
	second.command(t, "/gsc server survival")
	second.expect(t, "Waiting for survival.")
	second.command(t, "/gsc cancel")
	second.expect(t, "No longer waiting for survival.")
	g.release()
	first.expect(t, "gsc-connected-survival")
	second.command(t, "/server")
	second.expect(t, "lobby")
	if got := v.world.history(); got != "ping,First" {
		t.Fatalf("cancelled player moved: %s", got)
	}

	// A new, explicit intent still needs matching evidence and a new ping.
	second.command(t, "/gsc server survival")
	second.expect(t, "gsc-connected-survival")
	if got := v.world.history(); got != "ping,First,ping,Second" {
		t.Fatalf("warm join bypassed probe: %s", got)
	}
	g.check(t, 2, http.StatusAccepted)
}

func TestVelocityReferenceProvision(t *testing.T) {
	velocityFiles(t)
	if platform.GOOS != "linux" {
		t.Skip("reference stream transport requires Linux")
	}
	for _, route := range []string{"hostname", "command", "alias"} {
		t.Run(route, func(t *testing.T) {
			fixture := runtime.NewManagementReferenceFixture(t)
			h, backupID, _ := openDestroyedReferenceHTTP(t, fixture, true)
			before := fixture.CapabilityCounts(t)
			h.issueKey(t, []string{"server.inspect", "server.provision"})
			if route == "hostname" {
				bad := string(runtime.ManagementReferenceWakeRequest(t, "unknown-backup"))
				refused := newGate(t, h.handler, bad, false)
				launchVelocity(t, refused, h.secret, bad, "unknown", nil).checkRefusal(t, "")
				refused.check(t, 1, http.StatusConflict)
				assertWakeCalls(t, fixture, before, map[string]int{"hosting.instance.create": 0})
				assertNoReferenceAcceptance(t, h.controller)
			}
			body := string(runtime.ManagementReferenceWakeRequest(t, backupID))
			g := newGate(t, h.handler, body, true)
			private := &runtime.PrivateWakeTest{Controller: h.controller, Fixture: fixture, Backup: backupID}
			v := launchVelocity(t, g, h.secret, body, route, private)
			id := v.checkPair(t, g, route)
			g.check(t, 2, http.StatusAccepted)
			assertWakeCalls(t, fixture, before, map[string]int{"storage.object.get": 1, "hosting.instance.create": 1, "game.restore": 1, "execution.unit.start": 1})
			fixture.AssertRestoredWorld(t)
			verifyWakeOrder(t, h, id)
			verifyManifest(t, h, backupID)
		})
	}
}

func verifyWakeOrder(t *testing.T, h *referenceHTTP, id string) {
	t.Helper()
	stored, err := h.controller.Store.GetOperation(id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Record.Status != protocolstate.OperationSucceeded || readReferenceServer(t, h).LastOperation != id {
		t.Fatal("accepted operation did not own the ready server")
	}
	required := []string{"storage.object.get", "hosting.instance.create", "game.restore", "game.restore.inspect", "execution.unit.start", "game.readiness.check"}
	for _, step := range stored.Record.Steps {
		if step.Status != protocolstate.StepSucceeded {
			t.Fatalf("step %s = %s", step.CapabilityName, step.Status)
		}
		if len(required) > 0 && step.CapabilityName == required[0] {
			required = required[1:]
		}
	}
	if len(required) > 0 {
		t.Fatalf("missing or out of order: %v", required)
	}
}

func verifyManifest(t *testing.T, h *referenceHTTP, id string) {
	t.Helper()
	verifyManifestBytes(t, h, id, []byte("synthetic reference world"))
}

func verifyManifestBytes(t *testing.T, h *referenceHTTP, id string, world []byte) {
	t.Helper()
	stored, err := h.controller.Store.GetOperation(id)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Data struct {
			BackupID string `json:"backup_id"`
			Manifest struct {
				Objects []struct {
					Ref struct {
						Version string `json:"version_id"`
					} `json:"object_ref"`
					Checksum string `json:"checksum"`
				} `json:"objects"`
			} `json:"manifest"`
		} `json:"operation_data"`
	}
	if err = json.Unmarshal(stored.Record.Result, &result); err != nil {
		t.Fatal(err)
	}
	objects := result.Data.Manifest.Objects
	if result.Data.BackupID != id || len(objects) != 1 {
		t.Fatal("expected exactly one selected backup object")
	}
	want := fmt.Sprintf("%x", sha256.Sum256(world))
	if objects[0].Ref.Version != "stored-v1" || objects[0].Checksum != want {
		t.Fatal("unexpected backup version or digest")
	}
	t.Logf("creates=1 backup=%s version=%s sha256=%s", id, objects[0].Ref.Version, want)
}
