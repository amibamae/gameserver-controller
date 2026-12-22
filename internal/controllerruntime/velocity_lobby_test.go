package controllerruntime_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
)

// Match the official Velocity 3.4.0 build 566 artifact, supplied locally.
const velocityDigest = "fb599cbda6a6d01decce5e281f71f51cae7cacffcfafca32a09601f407b0583e"
const proxyConfig = `config-version = "2.7"
bind = "%s"
online-mode = false
force-key-authentication = false
player-info-forwarding-mode = "NONE"
enable-player-address-logging = false
[servers]
lobby = "%s"
other = "%s"
try = ["lobby"]
[forced-hosts]
[advanced]
compression-threshold = -1
login-ratelimit = 0
command-rate-limit = 0
log-player-connections = false
[query]
enabled = false
`

func velocityFiles(t *testing.T) (string, string) {
	t.Helper()
	jar := os.Getenv("GSC_VELOCITY_JAR")
	if jar == "" {
		t.Skip("set GSC_VELOCITY_JAR for the offline Velocity run")
	}
	runtimeJar, err := filepath.Abs(jar)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(runtimeJar)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != velocityDigest {
		t.Fatal("expected Velocity 3.4.0 build 566")
	}
	return runtimeJar, filepath.Join("..", "..", "plugins", "velocity", "build", "libs", "gsc-velocity-bridge-0.1.0.jar")
}

// Offline UUIDs of First, Second, Return and Refused, in order. No real accounts.
const bridgeSettings = `[bridge]
bind = "127.0.0.1"
port = %d
token-file = "%s/bridge.token"
proxy-instance-id = "staging-proxy"
[routing]
join-backends = []
fallback = "lobby"
auto-move = false
[security]
enforce-fallback = true
[tls]
enabled = false
[wake]
enabled = true
world = "survival"
hostname = "survival.test"
server-id = "reference-paper"
backup-id = "%s"
controller-port = %s
backend-port = %s
token-file = "%s/wake.token"
request-file = "%s/request.json"
allow-offline-test-clients = true
server-alias = %t
allowed-players = ["2f119bfe-a6bb-3983-8c44-17ec4196e6b4", "424ac88b-7531-3224-8934-922380568a46",
 "a0de07d4-b88f-338f-b233-1d6b6557d52c", "104ab5ff-2564-348f-a1e4-158ec25c6065"]
`

func bridgeConfig(t *testing.T, dir, api, body, backend string, alias bool, port int) string {
	t.Helper()
	var req struct {
		Params struct {
			Backup string `json:"restore_backup_id"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	root := filepath.ToSlash(dir)
	return fmt.Sprintf(bridgeSettings, port, root, req.Params.Backup,
		strings.TrimPrefix(api, "http://127.0.0.1:"), strings.TrimPrefix(backend, "127.0.0.1:"), root, root, alias)
}

func stageVelocity(t *testing.T, dir, plugin, config, settings, secret, body, bridgeKey string) {
	t.Helper()
	data, err := os.ReadFile(plugin)
	if err != nil {
		t.Fatal("build the bridge jar first: ", err)
	}
	files := map[string][]byte{
		"velocity.toml":                           []byte(config),
		"plugins/gsc-velocity-bridge.jar":         data,
		"plugins/gsc-velocity-bridge/config.toml": []byte(settings),
		"bridge.token":                            []byte(bridgeKey),
		"wake.token":                              []byte(secret),
		"request.json":                            []byte(body),
		"plugins/bStats/config.txt":               []byte("enabled=false\n"),
	}
	for file, contents := range files {
		path := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, contents, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

type lobbyRun struct {
	address             string
	lobby, world, other *wireBackend
}

type lobbySetup struct {
	run            *lobbyRun
	socket, bridge net.Listener
	key            string
}

func newLobbySetup(t *testing.T, mode string) lobbySetup {
	t.Helper()
	socket := localSocket(t)
	v := &lobbyRun{socket.Addr().String(), newWireBackend(t, "lobby", false), newWireBackend(t, "survival", mode == "ping"), newWireBackend(t, "other", false)}
	bridge := localSocket(t)
	key := rand.Text()
	return lobbySetup{v, socket, bridge, key}
}

func launchVelocity(t *testing.T, handler http.Handler, secret, body, mode string, private *runtime.PrivateWakeTest) *lobbyRun {
	t.Helper()
	setup := newLobbySetup(t, mode)
	v, bridge, key := setup.run, setup.bridge, setup.key
	publisherKey := key
	if mode == "wrongKey" {
		publisherKey = secret // A management key must never authenticate a bridge write.
	}
	bridgeClient := testBridge(t, bridge.Addr().String(), publisherKey)
	backend := v.world.addr
	if private != nil {
		backend = private.Start(t, bridgeClient, backend)
	} else {
		handler = v.publisher(t, handler, mode, bridgeClient)
	}
	return setup.start(t, handler, secret, body, mode, backend)
}

func (s lobbySetup) start(t *testing.T, handler http.Handler, secret, body, mode, backend string) *lobbyRun {
	t.Helper()
	jar, plugin := velocityFiles(t)
	v, socket, bridge, key := s.run, s.socket, s.bridge, s.key
	api := httptest.NewServer(handler)
	t.Cleanup(api.Close)
	dir := t.TempDir()
	stageVelocity(t, dir, plugin, fmt.Sprintf(proxyConfig, v.address, v.lobby.addr, v.other.addr), bridgeConfig(t, dir, api.URL, body, backend, mode == "alias", bridge.Addr().(*net.TCPAddr).Port), secret, body, key)
	bridge.Close()
	socket.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "java", "-Xmx256m", "-XX:ActiveProcessorCount=2", "-jar", jar)
	cmd.Dir = dir
	cmd.Env = []string{}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Log(strings.ReplaceAll(output.String(), secret, "[redacted]"))
		}
	})
	awaitProxy(t, v.address)
	return v
}

func awaitProxy(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp4", addr, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("Velocity did not listen on loopback")
}

func (v *lobbyRun) checkPair(t *testing.T, gate *provisionGate, route string) string {
	t.Helper()
	command := "/gsc server survival"
	if route == "alias" {
		command = "/server survival"
	}
	var first *lobbyPlayer
	if route == "hostname" {
		first = joinProxy(t, v.address, "First", "survival.test")
	} else {
		first = joinProxy(t, v.address, "First", "lobby.test")
		first.command(t, command)
		first.expect(t, "Waiting for survival.")
	}
	id := gate.accepted(t)
	second := joinProxy(t, v.address, "Second", "lobby.test")
	second.command(t, command)
	second.expect(t, "Waiting for survival.")
	old := joinProxy(t, v.address, "Return", "lobby.test")
	old.command(t, command)
	old.expect(t, "Waiting for survival.")
	old.Close()
	v.lobby.awaitLeave(t, "Return")
	replacement := joinProxy(t, v.address, "Return", "lobby.test")
	if events := v.world.history(); events != "" {
		t.Fatalf("before ready: %s", events)
	}
	gate.release()
	for _, p := range []*lobbyPlayer{first, second} {
		p.expect(t, "Connecting to survival.")
		p.expect(t, "gsc-connected-survival")
	}
	replacement.command(t, "/server")
	replacement.expect(t, "lobby")
	replacement.command(t, "/server other")
	replacement.expect(t, "gsc-connected-other")
	events := v.world.history()
	if events != "ping,First,Second" && events != "ping,Second,First" {
		t.Fatalf("unexpected survival events: %s", events)
	}
	if v.other.history() != "Return" {
		t.Fatalf("unmanaged route: %s", v.other.history())
	}
	t.Logf("route=%s accepted=%s survival=%s replacement=other after bare /server", route, id, events)
	return id
}

func (v *lobbyRun) checkRefusal(t *testing.T, want string) {
	t.Helper()
	p := joinProxy(t, v.address, "Refused", "lobby.test")
	p.command(t, "/gsc server survival")
	p.expect(t, "Waiting for survival.")
	p.expect(t, "Could not verify survival.")
	if events := v.world.history(); events != want {
		t.Fatalf("unexpected destination activity %q", events)
	}
	p.command(t, "/server")
	p.expect(t, "lobby")
	p.command(t, "/server other")
	p.expect(t, "gsc-connected-other")
}
