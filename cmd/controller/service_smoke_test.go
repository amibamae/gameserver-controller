package main

import (
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/config"
	"gopkg.in/yaml.v3"
)

const smokeAddress = "127.0.0.1:18443"

var smokeOperationPath = regexp.MustCompile("^/v1/operations/[0-9a-f]{32}$")

// TestServiceSmokeFixture drives the real controller outside the test process.
// The VM harness owns the service manager and reboot, not this fixture.
func TestServiceSmokeFixture(t *testing.T) {
	phase := os.Getenv("GSC_DISPOSABLE_SERVICE_PHASE")
	if phase == "" {
		t.Skip("only run by the disposable service VM harness")
	}
	root := os.Getenv("GSC_DISPOSABLE_SERVICE_ROOT")
	if !filepath.IsAbs(root) || filepath.Base(root) != "gsc-service-smoke" {
		t.Fatal("absolute disposable fixture directory required")
	}
	database := os.Getenv("GSC_DISPOSABLE_SERVICE_DB")
	if !filepath.IsAbs(database) || filepath.Base(database) != "gsc-service-smoke.db" {
		t.Fatal("absolute disposable fixture store path required")
	}
	switch phase {
	case "prepare":
		prepareServiceSmoke(t, root, database)
	case "seed":
		if _, err := os.Lstat(database); !os.IsNotExist(err) {
			t.Fatal("fixture seed refuses to touch an existing store")
		}
		issued := issueTestKey(t, database)
		saveSmokeFile(t, filepath.Join(root, "bearer"), []byte(issued.Secret))
	case "define", "verify":
		checkServiceSmoke(t, root, phase == "define")
	default:
		t.Fatal("unknown disposable fixture phase")
	}
}

func prepareServiceSmoke(t *testing.T, root, database string) {
	t.Helper()
	value, err := config.Load(filepath.Join(root, "controller.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range value.Adapters {
		value.Adapters[i].SecretRefs = nil
	}
	value.Controller.StateStore.Path = database
	value.Controller.ManagementAPI = config.ManagementAPI{
		Enabled: true, ListenAddress: smokeAddress, Audience: "controller-test",
		TLSCertificate: filepath.Join(root, "tls.crt"),
		TLSPrivateKey:  filepath.Join(root, "tls.key"),
	}
	writeServerCertificate(t, value.Controller.ManagementAPI.TLSCertificate, value.Controller.ManagementAPI.TLSPrivateKey)
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	saveSmokeFile(t, filepath.Join(root, "controller-idempotency-key-v1"), key)
	if err := config.Validate(value); err != nil {
		t.Fatal(err)
	}
	rendered, err := yaml.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	saveSmokeFile(t, filepath.Join(root, "controller.yaml"), rendered)
}

func checkServiceSmoke(t *testing.T, root string, define bool) {
	t.Helper()
	client := testHTTPSClient(t, filepath.Join(root, "tls.crt"))
	token, err := os.ReadFile(filepath.Join(root, "bearer"))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(90 * time.Second)
	location := filepath.Join(root, "operation-path")
	if define {
		trial := waitSmokeHTTP(t, client, string(token), "/v1/operations/not-found", deadline)
		trial.Body.Close()
		const request = `{"operation_type":"server.define","parameters":{"server_id":"server-1","environment_id":"staging","display_name":"Service fixture","hosting_profile":"vultr-small","storage_profile":"wasabi-worlds","game":{"adapter_id":"game.paper","release_channel":"stable"},"execution":{"adapter_id":"execution.systemd","profile":"paper-default"}}}`
		req, err := http.NewRequest(http.MethodPost, "https://"+smokeAddress+"/v1/servers", strings.NewReader(request))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+string(token))
		req.Header.Set("Idempotency-Key", "service-smoke-define")
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		path := resp.Header.Get("Location")
		if resp.StatusCode != http.StatusAccepted || !smokeOperationPath.MatchString(path) {
			t.Fatalf("fixture define: HTTP %d or invalid operation path", resp.StatusCode)
		}
		saveSmokeFile(t, location, []byte(path))
	}
	path, err := os.ReadFile(location)
	if err != nil || !smokeOperationPath.Match(path) {
		t.Fatal("invalid stored operation path")
	}
	for time.Now().Before(deadline) {
		resp := waitSmokeHTTP(t, client, string(token), string(path), deadline)
		var op struct {
			ID     string `json:"operation_id"`
			Status string `json:"status"`
			Target struct {
				ServerID      string `json:"server_id"`
				EnvironmentID string `json:"environment_id"`
			} `json:"target"`
		}
		err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&op)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || err != nil || op.ID != filepath.Base(string(path)) ||
			op.Target.ServerID != "server-1" || op.Target.EnvironmentID != "staging" {
			t.Fatalf("fixture state does not match original operation: HTTP %d", resp.StatusCode)
		}
		if op.Status == "succeeded" {
			t.Logf("verified original operation %s and its succeeded state", op.ID)
			return
		}
		if !define || op.Status == "failed" || op.Status == "needs_operator" || op.Status == "cancelled" {
			t.Fatalf("fixture operation has status %q", op.Status)
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("fixture operation did not succeed before deadline")
}

func waitSmokeHTTP(t *testing.T, client *http.Client, bearer, path string, deadline time.Time) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "https://"+smokeAddress+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	for time.Now().Before(deadline) {
		if resp, err := client.Do(req); err == nil {
			return resp
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("management HTTPS listener was not reachable")
	return nil
}

func saveSmokeFile(t *testing.T, path string, value []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.Write(value)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatal("could not persist fixture file")
	}
}
