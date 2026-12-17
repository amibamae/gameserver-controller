package controllerruntime_test

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	return runtimeJar, filepath.Join("..", "..", "plugins", "velocity", "build", "libs", "offline-lobby.jar")
}

func stageVelocity(t *testing.T, dir, plugin, config string) {
	t.Helper()
	data, err := os.ReadFile(plugin)
	if err != nil {
		t.Fatal("run offlineLobbyJar first: ", err)
	}
	files := map[string][]byte{
		"velocity.toml":             []byte(config),
		"plugins/offline-lobby.jar": data,
		"plugins/bStats/config.txt": []byte("enabled=false\n"),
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

func launchVelocity(t *testing.T, handler http.Handler, secret, body string, alias, refusePing bool) *lobbyRun {
	t.Helper()
	jar, plugin := velocityFiles(t)
	api := httptest.NewServer(handler)
	t.Cleanup(api.Close)
	socket := localSocket(t)
	v := &lobbyRun{socket.Addr().String(), newWireBackend(t, false), newWireBackend(t, refusePing), newWireBackend(t, false)}
	dir := t.TempDir()
	stageVelocity(t, dir, plugin, fmt.Sprintf(proxyConfig, v.address, v.lobby.addr, v.other.addr))
	socket.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "java", "-Xmx256m", "-XX:ActiveProcessorCount=2", "-jar", jar)
	cmd.Dir = dir
	cmd.Env = []string{
		"GSC_TEST_ALIAS=" + fmt.Sprint(alias), "GSC_TEST_BEARER=" + secret, "GSC_TEST_REQUEST=" + body,
		"GSC_TEST_PORT=" + strings.TrimPrefix(api.URL, "http://127.0.0.1:"),
		"GSC_TEST_BACKEND=" + strings.TrimPrefix(v.world.addr, "127.0.0.1:"),
	}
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
		first.expect(t, "gsc-waiting")
	}
	id := gate.accepted(t)
	second := joinProxy(t, v.address, "Second", "lobby.test")
	second.command(t, command)
	second.expect(t, "gsc-waiting")
	old := joinProxy(t, v.address, "Return", "lobby.test")
	old.command(t, command)
	old.expect(t, "gsc-waiting")
	old.Close()
	v.lobby.awaitLeave(t, "Return")
	replacement := joinProxy(t, v.address, "Return", "lobby.test")
	if events := v.world.history(); events != "" {
		t.Fatalf("before ready: %s", events)
	}
	gate.release()
	for _, p := range []*lobbyPlayer{first, second} {
		p.expect(t, "gsc-confirmed-"+id)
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
	p.expect(t, "gsc-waiting")
	p.expect(t, "gsc-refused")
	if events := v.world.history(); events != want {
		t.Fatalf("unexpected destination activity %q", events)
	}
	p.command(t, "/server")
	p.expect(t, "lobby")
	p.command(t, "/server other")
	p.expect(t, "gsc-connected-other")
}
