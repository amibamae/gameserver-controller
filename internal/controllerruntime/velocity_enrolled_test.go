package controllerruntime_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	platform "runtime"
	"sync"
	"testing"
	"time"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
)

const offlineGuest = "10.77.0.2"

// The shipping binary must never share a network with a live provider.
// The CI launcher creates only lo, with a separate private guest address.
func TestVelocityEnrolledWake(t *testing.T) {
	binary := isolatedController(t)
	for _, mode := range []string{"hostname", "command", "alias"} {
		t.Run(mode, func(t *testing.T) { runEnrolledWake(t, binary, mode) })
	}
}

func isolatedController(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("GSC_OFFLINE_CONTROLLER")
	if binary == "" {
		t.Skip("requires the isolated enrolled-wake launcher")
	}
	if platform.GOOS != "linux" || !filepath.IsAbs(binary) {
		t.Fatal("expected a native Linux controller executable")
	}
	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 1 || interfaces[0].Flags&net.FlagLoopback == 0 {
		t.Fatal("enrolled wake requires an isolated loopback-only network namespace")
	}
	velocityFiles(t)
	return binary
}

func runEnrolledWake(t *testing.T, binary, mode string) {
	t.Helper()
	fixture := runtime.NewManagementReferenceFixture(t)
	wake, seed := fixture.PrepareEnrolledWake(t, offlineGuest)
	exerciseEnrolledWake(t, binary, mode, fixture, wake, seed, nil)
}

func exerciseEnrolledWake(t *testing.T, binary, mode string, fixture runtime.ManagementReferenceFixture, wake *runtime.EnrolledWake, seed *runtime.Runtime, paper *paperScenario) {
	t.Helper()
	h := serveReferenceHTTP(t, seed)
	h.issueKey(t, wakeReferencePermissions)
	backup := backupStoppedReferenceServer(t, h)
	if paper != nil {
		stored, err := wake.StoredPaperWorld(paper.world)
		if err != nil {
			t.Fatal(err)
		}
		paper.verifyStoredWorld(t, stored)
	}
	destroyReferenceServerWithBackup(t, h, backup)
	h.issueKey(t, []string{"server.inspect", "server.provision"})
	h.close(t)
	before := fixture.CapabilityCounts(t)
	body := string(runtime.ManagementReferenceWakeRequest(t, backup))
	setup := newLobbySetup(t, mode)
	if paper != nil {
		setup.run.lobby = &wireBackend{addr: paper.lobby.addr}
	}
	api, local := localSocket(t), localSocket(t)
	spec := wake.Command(t, api.Addr().String(), referenceHTTPAudience, setup.bridge.Addr().String(), setup.key, backup, local.Addr().(*net.TCPAddr).Port)
	gate := newGate(t, managementForwarder(t, api.Addr().String(), spec), body, true)
	lobby := setup.start(t, gate, h.secret, body, mode, local.Addr().String())
	address := api.Addr().String()
	api.Close()
	local.Close()
	stop := startEnrolledController(t, binary, spec, address)
	var id string
	if paper == nil {
		release := gate.release
		gate.release = func() {
			release()
			wake.Enroll(t, backup, lobby.world.addr)
		}
		id = lobby.checkPair(t, gate, mode)
	} else {
		id = paper.checkPair(t, lobby.address, gate, wake, backup)
	}
	gate.check(t, 2, http.StatusAccepted)
	stop()
	assertWakeCalls(t, fixture, before, map[string]int{"storage.object.get": 1, "hosting.instance.create": 1, "game.restore": 1, "execution.unit.start": 1})
	after := serveReferenceHTTP(t, wake.Verify(t))
	after.secret = h.secret
	verifyWakeOrder(t, after, id)
	if paper == nil {
		fixture.AssertRestoredWorld(t)
		verifyManifest(t, after, backup)
	} else {
		verifyManifestBytes(t, after, backup, paper.world)
	}
}

// Only the fault-injection gate sits between Velocity's loopback HTTP client
// and management HTTPS. It forwards the real request and drops the first 202.
func managementForwarder(t *testing.T, address string, spec runtime.WakeCommand) http.Handler {
	t.Helper()
	target, err := url.Parse("https://" + address)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: spec.Roots}}
	t.Cleanup(transport.CloseIdleConnections)
	proxy.Transport = transport
	return proxy
}

func startEnrolledController(t *testing.T, binary string, spec runtime.WakeCommand, address string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binary, "serve", "--config", spec.Config)
	cmd.Dir = filepath.Dir(spec.Config)
	cmd.Env = spec.Env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var result error
	go func() { result = cmd.Wait(); close(done) }()
	stop := sync.OnceFunc(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			cancel()
			<-done
		}
		if result != nil {
			t.Errorf("controller serve exited: %v: %s", result, stderr.String())
		}
	})
	t.Cleanup(stop)
	waitForController(t, address, spec, done)
	return stop
}

func waitForController(t *testing.T, address string, spec runtime.WakeCommand, done <-chan struct{}) {
	t.Helper()
	deadline := time.After(15 * time.Second)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			t.Fatal("controller serve exited before listening")
		case <-deadline:
			t.Fatalf("controller serve did not listen on %s", address)
		case <-tick.C:
			conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp4", address, &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: spec.Roots})
			if err == nil {
				conn.Close()
				return
			}
		}
	}
}
