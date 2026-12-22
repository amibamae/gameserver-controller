package controllerruntime

import (
	"context"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

const wakeAdapters = `adapters:
  - id: integration.lobby
    category: integration
    implementation: velocity
    secret_refs:
      bridge_token: {secret_ref: "systemd-credential://bridge", purpose: local bridge}
      wake_client_cert: {secret_ref: "systemd-credential://cert", purpose: relay client}
      wake_client_key: {secret_ref: "systemd-credential://key", purpose: relay client}
      wake_guest_ca: {secret_ref: "systemd-credential://issuer", purpose: staging guest issuer}
    velocity:
      environment_id: staging
      bridge_url: %q
      proxy_instance_id: %q
      wake:
        server_id: reference-paper
        backend_id: survival
        backup_id: %q
        inventory_adapter_id: hosting.inventory
        enrollment_path: %q
        local_port: %d
        relay_port: %d
  - id: hosting.inventory
    category: hosting
    implementation: vultr
    secret_refs:
      api_token: {secret_ref: "systemd-credential://reader", purpose: synthetic inventory}
    vultr: {environment_id: staging}
`

func wakeConfig(t *testing.T, f referenceFixture, root, bridge string, port int) config.Config {
	t.Helper()
	text := stagingWakeText(t, f, root)
	adapters := fmt.Sprintf(wakeAdapters, bridge, "lobby", "backup-1", filepath.Join(f.dir, "guest.der"), port, 25566)
	text = withWakeAdapters(text, adapters)
	return f.load(t, text)
}

func withWakeAdapters(text, adapters string) string {
	return strings.NewReplacer("adapters:\n", adapters, "game: game.paper}", "game: game.paper, integration: integration.lobby}").Replace(text)
}

func stagingWakeText(t *testing.T, f referenceFixture, root string) string {
	t.Helper()
	text := f.backupConfigText(t, root) + referenceProvisionRestoreYAML
	return strings.NewReplacer(
		"production_backup_access: read_only", "production_backup_access: none", "provider: reference", "provider: vultr",
		"capacity_limit: 2", "capacity_limit: 1", "capacity_group_limit: 2", "capacity_group_limit: 1").Replace(text)
}

func TestVelocityWakeScope(t *testing.T) {
	f := prepareReferenceFixture(t)
	value := wakeConfig(t, f, f.dir, "http://127.0.0.1:9999", 25567)
	profile := value.Adapters[0]
	v, _ := config.SettingsOf[*VelocitySettings](profile)
	w := v.Wake
	if _, err := prepareVelocity(value, profile, "1.0.0", unavailableCredentials{}, false); err != nil {
		t.Fatal(err)
	}
	ref := value.Servers[0].Lifecycle.Reference
	for _, tc := range []struct {
		name   string
		change func()
		want   string
	}{
		{"off host", func() { v.BridgeURL = "https://bridge.invalid" }, "Velocity wake requires a numeric loopback staging bridge"},
		{"unbounded", func() { ref.CapacityLimit = 2 }, "Velocity wake requires a single VM and disabled destroy"},
		{"delete", func() { ref.AllowDestroy = true }, "Velocity wake requires a single VM and disabled destroy"},
		{"no restore", func() { ref.Restore.ProvisionFromBackup = false }, "Velocity wake requires staging Vultr provision from backup"},
		{"production", func() { value.Environments[1].Classification = "production" }, "Velocity wake requires an isolated staging server"},
		{"shared token", func() { profile.SecretRefs["wake_client_key"] = profile.SecretRefs["bridge_token"] }, "Velocity wake and inventory credentials must be distinct"},
		{"relative", func() { w.EnrollmentPath = "guest.der" }, "Velocity wake requires an absolute enrollment path and both ports"},
		{"idle shutdown", func() { value.Servers[0].Lifecycle.IdleShutdown = "1m" }, "Velocity wake requires its own proxy binding without network routes or idle shutdown"},
		{"shared proxy", func() {
			value.Servers = append(value.Servers, config.ServerProfile{Network: &config.ServerNetwork{Proxy: profile.ID}})
		}, "Velocity wake requires a dedicated proxy adapter"},
		{"creator", func() { w.InventoryAdapterID = referenceHosting }, "Velocity requires one wake route with separate staging Vultr inventory"},
		{"unpinned", func() { w.BackupID = "" }, "Velocity wake requires a backend and backup"},
		{"no issuer", func() { delete(profile.SecretRefs, "wake_guest_ca") }, "Velocity wake requires wake_client_cert, wake_client_key and wake_guest_ca"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fresh, err := config.Load(f.configPath)
			if err != nil {
				t.Fatal(err)
			}
			value = fresh
			profile = value.Adapters[0]
			v, _ = config.SettingsOf[*VelocitySettings](profile)
			w = v.Wake
			ref = value.Servers[0].Lifecycle.Reference
			tc.change()
			_, err = prepareVelocity(value, profile, "1.0.0", unavailableCredentials{}, false)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}

func TestVelocityWakeStartup(t *testing.T) {
	f := prepareReferenceFixture(t)
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenBolt(filepath.Join(f.dir, "wake.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := &Runtime{Store: db, Schemas: schemas}
	stop, err := r.StartVelocityWake(t.Context(), config.Config{}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	verifyWakeStartup(t, f, f.dir, func(v config.Config) *Runtime {
		// The real stream adapters require Linux. Exercise the service entry
		// point here with their resolved profile and a real temporary store.
		p := referenceProfile{server: v.Servers[0], restore: &workflow.ServerRestoreProfile{}, provision: workflow.ServerProvisionProfile{BackupStorageAdapterID: referenceStorage}}
		r.referenceProfiles = &referenceProfiles{servers: map[string]referenceProfile{referenceServer: p}}
		return r
	})
}

func TestVelocityWakeConfiguredRuntime(t *testing.T) {
	requireReferenceLocalStreams(t)
	f := prepareReferenceFixture(t)
	verifyWakeStartup(t, f, privateReferenceStreamRoot(t), func(v config.Config) *Runtime {
		if err := Validate(v); err != nil {
			t.Fatal(err)
		}
		r, err := f.build(t, v, f.credentials)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close() })
		return r
	})
}

func localWakeBridge() (*httptest.Server, <-chan struct{}) {
	started := make(chan struct{}, 1)
	info := &fakeBridge{instanceID: "lobby"}
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/info" {
			info.ServeHTTP(w, r)
			return
		}
		if r.Method == "GET" && r.Header.Get("Authorization") == "Bearer bridge-secret" {
			select {
			case started <- struct{}{}:
			default:
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	return bridge, started
}

func verifyWakeStartup(t *testing.T, f referenceFixture, root string, build func(config.Config) *Runtime) {
	t.Helper()
	bridge, started := localWakeBridge()
	defer bridge.Close()
	issuer := newBridgeTestCA(t, "guest")
	cert, key := newBridgeTestCA(t, "controller").issue(t, x509.ExtKeyUsageClientAuth, nil)
	for name, data := range map[string][]byte{"bridge": []byte("bridge-secret"), "cert": cert, "key": key, "issuer": issuer.pem} {
		if err := os.WriteFile(filepath.Join(f.credentials, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	listener := testTCP(t, "127.0.0.1")
	address := listener.Addr().(*net.TCPAddr)
	value := wakeConfig(t, f, root, bridge.URL, address.Port)
	r := build(value)
	ctx, fail := context.WithCancelCause(t.Context())
	defer fail(nil)
	if stop, err := r.StartVelocityWake(ctx, value, f.credentials, fail); err == nil {
		stop()
		t.Fatal("missing inventory credential accepted")
	} else if err.Error() != "Velocity inventory credential unavailable" {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.credentials, "reader"), []byte("synthetic-read"), 0600); err != nil {
		t.Fatal(err)
	}
	if stop, err := r.StartVelocityWake(ctx, value, f.credentials, fail); err == nil {
		stop()
		t.Fatal("occupied relay port was accepted")
	} else if !strings.HasPrefix(err.Error(), "bind private Velocity listener: ") {
		t.Fatal(err)
	}
	listener.Close()
	stop, err := r.StartVelocityWake(ctx, value, f.credentials, fail)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	case <-time.After(4 * time.Second):
		t.Fatal("no authenticated pending wake query")
	}
	stop()
	reopened, err := net.ListenTCP("tcp4", address)
	if err != nil {
		t.Fatal("shutdown did not release the listener", err)
	}
	reopened.Close()
}
