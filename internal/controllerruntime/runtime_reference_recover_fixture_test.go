package controllerruntime

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	recoverBackend       = "paper-main"
	recoverBackendHost   = "paper-main.staging.mc.example.com:25565"
	recoverProxyInstance = "proxy-staging-1"
	recoverHealthCheck   = "paper.tick-health"
	// referenceHealthFile, when present, holds the result the scripted game
	// reports for every health check. Without it the game is healthy.
	referenceHealthFile  = "game-health.json"
	referenceRecoverYAML = `        recover:
          health_check_ids: [paper.tick-health]
          grace_period_seconds: 30
          max_attempts: 2
          window: 6h
          cooldown: 30m
`
)

func (p *referenceProvider) gameTarget() referenceDocument {
	return referenceDocument{"server_id": referenceServer, "environment_id": referenceEnvironment, "instance_ref": p.instance()}
}

// restartUnit replaces the running incarnation the request names, only after
// a confirmed save and never by force.
func (p *referenceProvider) restartUnit(unit referenceUnitState, input, result referenceDocument) (referenceDocument, error) {
	save, _ := input["save_confirmation"].(referenceDocument)
	if input["expected_runtime_id"] != unit.runtimeID() || input["force"] != false || save["outcome"] != "confirmed" {
		return nil, errors.New("restart does not name the running unit and a confirmed save")
	}
	previous := unit.runtimeID()
	unit.State = "stopped"
	result, err := p.changeUnit(unit, result, "stopped", "running")
	if err != nil {
		return nil, err
	}
	unit.Starts++
	result["target"], result["release_id"] = input["target"], input["release_id"]
	result["previous_runtime_id"], result["runtime_id"] = previous, unit.runtimeID()
	result["clean_stop_confirmed"], result["force_used"], result["persistent_data_preserved"] = true, false, true
	return result, nil
}

func (p *referenceProvider) gameHealth(input referenceDocument, now string) (referenceDocument, error) {
	check := "pass"
	if err := referenceReadJSON(filepath.Join(p.directory, referenceHealthFile), &check); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	health := map[string]string{"pass": "healthy", "warn": "degraded", "fail": "unhealthy", "unknown": "unknown"}[check]
	return referenceDocument{"server_id": input["server_id"], "environment_id": input["environment_id"], "instance_ref": input["instance_ref"],
		"game_release_id": input["game_release_id"], "health": health, "diagnostics_redacted": true, "observed_at": now,
		"check_results": []referenceDocument{{"check_id": recoverHealthCheck, "check_version": "1", "result": check, "observed_at": now}}}, nil
}

// recoverBridge is a loopback stand-in for the Velocity plugin. Like the
// plugin, it drains only a registered backend. Each change is recorded with
// the saves and restarts that had already reached the adapters.
type recoverBridge struct {
	directory string
	mu        sync.Mutex
	state     string
	instance  json.RawMessage
	address   string
	// unhealthy is a registered backend whose health probe misses.
	unhealthy bool
	changes   []recoverBridgeChange
}

type recoverBridgeChange struct {
	Action          string
	Saves, Restarts int
}

func (b *recoverBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	status, reply := http.StatusUnauthorized, any(referenceDocument{"error": "unauthorized"})
	if r.Header.Get("Authorization") == "Bearer bridge-secret" {
		status, reply = b.route(r)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// The client reports a broken reply; the handler has no one else to tell.
	_ = json.NewEncoder(w).Encode(reply)
}

func (b *recoverBridge) route(r *http.Request) (int, any) {
	const backend = "/v1/backends/" + recoverBackend
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/info":
		return http.StatusOK, referenceDocument{"api_version": "1", "proxy_platform": "velocity", "proxy_version": "3.4.0",
			"proxy_instance_id": recoverProxyInstance, "features": []string{}}
	case "GET " + backend:
		return http.StatusOK, b.view()
	case "POST " + backend + "/drain":
		return b.drain()
	case "PUT " + backend:
		return b.register(r)
	}
	return http.StatusNotFound, referenceDocument{"error": "not_found"}
}

func (b *recoverBridge) drain() (int, any) {
	b.record("drain")
	if b.state == "unregistered" {
		return http.StatusNotFound, referenceDocument{"error": "backend_not_found"}
	}
	b.state = "draining"
	return http.StatusOK, b.view()
}

func (b *recoverBridge) register(r *http.Request) (int, any) {
	var body struct {
		Instance json.RawMessage `json:"instance_ref"`
		Address  string          `json:"address"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return http.StatusBadRequest, referenceDocument{"error": "invalid_request"}
	}
	b.record("register")
	b.state, b.instance, b.address = "registered", body.Instance, body.Address
	return http.StatusOK, b.view()
}

func (b *recoverBridge) view() referenceDocument {
	view := referenceDocument{"backend_id": recoverBackend, "registration": b.state, "routable": b.state == "registered" && !b.unhealthy,
		"observed_at": time.Now().UTC().Format(time.RFC3339Nano)}
	if b.state != "unregistered" {
		view["instance_ref"], view["address"] = b.instance, b.address
	}
	return view
}

func (b *recoverBridge) record(action string) {
	b.changes = append(b.changes, recoverBridgeChange{
		Action: action, Saves: b.reached("game", "game.save.request"), Restarts: b.reached("execution", "execution.unit.restart"),
	})
}

// reached counts the calls of capability that an adapter has logged.
func (b *recoverBridge) reached(category, capability string) int {
	data, err := os.ReadFile(filepath.Join(b.directory, category+".jsonl"))
	if err != nil {
		return -1
	}
	return strings.Count(string(data), `"capability":"`+capability+`"`)
}

// observed returns the backend's registration state and address, and every
// change the controller asked for.
func (b *recoverBridge) observed() (state, address string, changes []recoverBridgeChange) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state, b.address, append([]recoverBridgeChange(nil), b.changes...)
}

// setUnhealthy makes a registered backend miss, or pass, its health probe.
func (b *recoverBridge) setUnhealthy(unhealthy bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.unhealthy = unhealthy
}

// recoverFixture is a reference controller whose server sits behind the real
// Velocity adapter and that bridge, with the recover block set.
type recoverFixture struct {
	interruptedReferenceController
	bridge *recoverBridge
}

func newRecoverFixture(t *testing.T) recoverFixture {
	t.Helper()
	f := prepareReferenceFixture(t)
	bridge, text := f.startRecoverBridge(t)
	return recoverFixture{interruptedReferenceController: newInterruptedReference(t, f, text), bridge: bridge}
}

// startRecoverBridge serves a bridge with the backend registered and returns
// it with the configuration text that uses it.
func (f referenceFixture) startRecoverBridge(t *testing.T) (*recoverBridge, string) {
	t.Helper()
	for name, value := range map[string]string{"velocity-staging-bridge-token": "bridge-secret", "cloudflare-staging-dns-token": "dns-secret"} {
		if err := os.WriteFile(filepath.Join(f.credentials, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bridge := &recoverBridge{directory: f.dir, state: "registered", instance: referenceJSON(t, referenceInstance()), address: recoverBackendHost}
	server := httptest.NewServer(bridge)
	t.Cleanup(server.Close)
	return bridge, f.recoverConfigText(t, server.URL)
}

// recoverConfigText puts the reference server behind a Velocity proxy with one
// hostname backend and enables recovery.
func (f referenceFixture) recoverConfigText(t *testing.T, bridgeURL string) string {
	t.Helper()
	text := replaceReferenceConfig(t, f.configText(t, false), "    network: {join_mode: none}\n", `    network:
      join_mode: proxy
      proxy: integration.velocity
      dns: integration.cloudflare-dns
      backend_hostname_template: "{backend}.{environment}.mc.example.com"
      backends: [{id: `+recoverBackend+`, port: 25565}]
`)
	text = replaceReferenceConfig(t, text, "\nenvironments:\n", `
  - id: integration.velocity
    category: integration
    implementation: velocity
    secret_refs:
      bridge_token: {secret_ref: "systemd-credential://velocity-staging-bridge-token", purpose: staging proxy bridge token}
    velocity: {environment_id: staging, bridge_url: "`+bridgeURL+`", proxy_instance_id: `+recoverProxyInstance+`, timeout: 2s}
  - id: integration.cloudflare-dns
    category: integration
    implementation: cloudflare
    secret_refs:
      api_token: {secret_ref: "systemd-credential://cloudflare-staging-dns-token", purpose: staging DNS edit token}
    cloudflare: {environment_id: staging, zone_id: 0123456789abcdef0123456789abcdef, zone_name: example.com}
environments:
`)
	return text + referenceRecoverYAML
}

// startReady starts the controller and provisions the reference server.
func (f recoverFixture) startReady(t *testing.T) *Runtime {
	t.Helper()
	controller := f.start(t)
	provisionReferenceBackupServer(t, f.ctx, controller)
	return controller
}

func (f recoverFixture) setHealth(t *testing.T, result string) {
	t.Helper()
	if err := referenceWriteJSON(filepath.Join(f.f.dir, referenceHealthFile), result); err != nil {
		t.Fatal(err)
	}
}

func recoverRequest(key string) referenceRequest {
	return referenceRequest{"server.recover", key, referenceDocument{"expected_instance_ref": referenceInstance()}}
}

// OpenRecoverable opens the reference controller behind a loopback Velocity
// bridge with the recover block set.
func (f ManagementReferenceFixture) OpenRecoverable(t *testing.T) *Runtime {
	t.Helper()
	_, text := f.f.startRecoverBridge(t)
	return f.f.openConfig(t, text)
}

// FailGameHealth makes every later game health check report unhealthy.
func (f ManagementReferenceFixture) FailGameHealth(t *testing.T) {
	t.Helper()
	if err := referenceWriteJSON(filepath.Join(f.f.dir, referenceHealthFile), "fail"); err != nil {
		t.Fatal(err)
	}
}

func ManagementReferenceRecoverRequest(t *testing.T) json.RawMessage {
	t.Helper()
	return referenceJSON(t, referenceDocument{"operation_type": "server.recover", "parameters": recoverRequest("").parameters})
}
