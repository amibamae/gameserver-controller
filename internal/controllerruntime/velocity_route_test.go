package controllerruntime

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/velocityproxy"
)

type scriptedWake struct {
	op          store.OperationRecord
	server      store.LogicalServer
	reservation store.CapacityReservation
	guest       VelocityGuest
}

func (s *scriptedWake) GetOperation(string) (store.StoredOperation, error) {
	return store.StoredOperation{Record: s.op}, nil
}
func (s *scriptedWake) GetLogicalServer(string, string) (store.StoredLogicalServer, error) {
	return store.StoredLogicalServer{Record: s.server}, nil
}
func (s *scriptedWake) GetCapacityReservation(string) (store.CapacityReservation, error) {
	return s.reservation, nil
}

func scriptedPublisher(t *testing.T, route VelocityRoute, peer velocityproxy.PrivatePeer, id string) (*wakePublisher, *scriptedWake) {
	t.Helper()
	ref := velocityproxy.ResourceRef{AdapterID: referenceHosting, EnvironmentID: "staging", ResourceKind: "instance", ExternalID: referenceReplacement}
	now := time.Now()
	world := restoredWorld{Server: referenceServer, Environment: "staging", State: "ready", Generation: "restored", Backup: route.BackupID, Instance: ref,
		Ready: velocityproxy.ReadinessAssertion{InstanceRef: ref, ServerID: referenceServer, EnvironmentID: "staging", ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(time.Minute)}}
	s := &scriptedWake{
		op: store.OperationRecord{OperationID: id, OperationType: "server.provision", Status: protocolstate.OperationSucceeded,
			Target:          store.OperationTarget{EnvironmentID: "staging", ServerID: referenceServer},
			RequestSnapshot: store.RequestSnapshot{Parameters: referenceJSON(t, referenceProvisionSelection{HostingAdapterID: referenceHosting, RestoreBackupID: route.BackupID})},
			Result:          referenceJSON(t, referenceDocument{"operation_type": "server.provision", "operation_data": world})},
		server: store.LogicalServer{ServerID: referenceServer, EnvironmentID: "staging", LifecycleState: protocolstate.ServerReady, DataGenerationStatus: "known",
			DataGenerationID: "restored", LastOperationID: id, InstanceRef: referenceJSON(t, ref)},
		reservation: store.CapacityReservation{OperationID: id, ServerID: referenceServer, EnvironmentID: "staging", ProviderAdapterID: referenceHosting,
			ProviderInstanceID: referenceReplacement, State: store.CapacityActive, ResourceKey: "synthetic"},
		guest: VelocityGuest{ResourceKey: "synthetic", Instance: ref, Peer: peer},
	}
	route.Lookup = func(context.Context, string) (VelocityGuest, error) { return s.guest, nil }
	return &wakePublisher{VelocityRoute: route, store: s}, s
}

func TestVelocityRouteEvidence(t *testing.T) {
	const readiness = "wake readiness is no longer current"
	const inventory = "private guest does not match the wake reservation"
	const reservation = "wake has no matching active reservation"
	for _, tc := range []struct {
		name  string
		alter func(*scriptedWake)
		want  string
	}{
		{"current", func(*scriptedWake) {}, ""},
		{"different operation", func(s *scriptedWake) { s.op.OperationID = "other" }, "wake requires a successful staging provision"},
		{"production", func(s *scriptedWake) { s.op.Target.EnvironmentID = "production" }, "wake requires a successful staging provision"},
		{"different request", func(s *scriptedWake) { s.op.RequestSnapshot.Parameters = nil }, "wake provision does not match the pinned request"},
		{"failed restore", func(s *scriptedWake) { s.op.Result = nil }, "wake result does not identify the restored staging world"},
		{"inactive", func(s *scriptedWake) { s.reservation.State = "" }, reservation},
		{"old VM", func(s *scriptedWake) { s.reservation.ProviderInstanceID = referenceVM }, reservation},
		{"other key", func(s *scriptedWake) { s.guest.ResourceKey = "unrelated" }, inventory},
		{"other guest", func(s *scriptedWake) { s.guest.Instance.ExternalID = referenceVM }, inventory},
		{"changed generation", func(s *scriptedWake) { s.server.DataGenerationID = "next" }, readiness},
		{"changed operation", func(s *scriptedWake) { s.server.LastOperationID = "old" }, readiness},
		{"missing instance", func(s *scriptedWake) { s.server.InstanceRef = nil }, readiness},
		{"expired", func(s *scriptedWake) {
			var result struct {
				Type string        `json:"operation_type"`
				Data restoredWorld `json:"operation_data"`
			}
			if err := json.Unmarshal(s.op.Result, &result); err != nil {
				t.Fatal(err)
			}
			result.Data.Ready.ExpiresAt = time.Now().Add(-time.Millisecond)
			s.op.Result = referenceJSON(t, result)
		}, readiness},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, s := scriptedPublisher(t, testRoute(nil, "backup"), velocityproxy.PrivatePeer{}, "provision")
			tc.alter(s)
			_, err := w.prove(t.Context(), "provision")
			if (err == nil) != (tc.want == "") || err != nil && err.Error() != tc.want {
				t.Fatalf("proof: %v, want %q", err, tc.want)
			}
		})
	}
}

func TestVelocityPrivateIdentities(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1"} {
		t.Run(host, func(t *testing.T) {
			paper := testTCP(t, host)
			peer, creds := privateFixture(t, paper.Addr().String())
			route := testRoute(creds, "backup")
			expectRefusal := func(p velocityproxy.PrivatePeer, want string) {
				t.Helper()
				conn, err := p.Open(t.Context(), route.TLS, creds)
				if conn != nil {
					conn.Close()
				}
				if err == nil || err.Error() != want {
					t.Fatalf("peer returned %v, want %q", err, want)
				}
			}
			other := peer
			other.Address = netip.MustParseAddrPort("192.0.2.1:25565")
			expectRefusal(other, "invalid private Paper peer")
			other = peer
			other.LeafSHA256[0] ^= 1
			expectRefusal(other, "private Paper authentication failed")
			conn, err := peer.Open(t.Context(), route.TLS, creds)
			if err != nil {
				t.Fatal(err)
			}
			conn.Close()
			impostor := newBridgeTestCA(t, "impostor")
			creds["controller"], creds["key"] = impostor.issue(t, x509.ExtKeyUsageClientAuth, nil)
			expectRefusal(peer, "private Paper authentication failed")
			// Matching issuer name selects the certificate on the client. The
			// server must still verify the signature before acknowledging it.
			lookalike := newBridgeTestCA(t, "controller")
			creds["controller"], creds["key"] = lookalike.issue(t, x509.ExtKeyUsageClientAuth, nil)
			expectRefusal(peer, "private Paper peer did not confirm mutual authentication")
			paper.SetDeadline(time.Now().Add(100 * time.Millisecond))
			if c, err := paper.Accept(); err == nil {
				c.Close()
				t.Fatal("preflight or rejected peer touched Paper")
			}
		})
	}
}

func TestVelocityPrivatePeerChangedDuringAuthentication(t *testing.T) {
	paper := testTCP(t, "127.0.0.1")
	peer, creds := privateFixture(t, paper.Addr().String())
	w, s := scriptedPublisher(t, testRoute(creds, "backup"), peer, "provision")
	proof, err := w.prove(t.Context(), "provision")
	if err != nil {
		t.Fatal(err)
	}
	s.guest.Peer.LeafSHA256[0] ^= 1
	if _, err = w.open(t.Context(), proof); err == nil || err.Error() != "Velocity wake changed during private authentication" {
		t.Fatalf("unexpected recheck: %v", err)
	}
}

func TestVelocityPrivateStream(t *testing.T) {
	paper := testTCP(t, "127.0.0.1")
	peer, creds := privateFixture(t, paper.Addr().String())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := peer.Open(ctx, testRoute(creds, "backup").TLS, creds)
	if err != nil {
		t.Fatal(err)
	}
	proxy, local := net.Pipe()
	defer proxy.Close()
	done := make(chan struct{})
	go func() { defer close(done); velocityproxy.ForwardPaper(ctx, local, conn) }()
	deadline, _ := ctx.Deadline()
	paper.SetDeadline(deadline)
	backend, err := paper.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	backend.SetDeadline(deadline)
	proxy.SetDeadline(deadline)
	for _, pair := range [][2]net.Conn{{proxy, backend}, {backend, proxy}} {
		if _, err := io.WriteString(pair[0], "hello"); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 5)
		if _, err := io.ReadFull(pair[1], b); err != nil || string(b) != "hello" {
			t.Fatalf("relay: %q %v", b, err)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stream survived cancellation")
	}
}

// Simulate a bridge that applied a PUT but lost the successful reply.
// A second poll must see no outstanding request and must not re-register.
func TestVelocityRouteAmbiguousRegistration(t *testing.T) {
	paper := testTCP(t, "127.0.0.1")
	peer, creds := privateFixture(t, paper.Addr().String())
	w, s := scriptedPublisher(t, testRoute(creds, "backup"), peer, "provision")
	w.address = testTCP(t, "127.0.0.1").Addr().String()
	var writes atomic.Int32
	token := rand.Text()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/info", func(out http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			out.WriteHeader(401)
			return
		}
		io.WriteString(out, `{"api_version":"1","proxy_instance_id":"staging"}`)
	})
	mux.HandleFunc("PUT /v1/backends/survival", func(out http.ResponseWriter, _ *http.Request) {
		writes.Add(1)
		out.WriteHeader(http.StatusBadGateway)
	})
	mux.HandleFunc("GET /v1/backends/survival", func(out http.ResponseWriter, _ *http.Request) {
		state := map[string]any{"backend_id": "survival", "registration": "unregistered", "observed_at": time.Now()}
		if writes.Load() == 0 {
			state["pending_wake_operation"] = "provision"
		} else {
			state["registration"] = "registered"
			state["instance_ref"] = s.guest.Instance
			state["address"] = w.address
		}
		_ = json.NewEncoder(out).Encode(state)
	})
	api := httptest.NewServer(mux)
	defer api.Close()
	const ref = "systemd-credential://bridge"
	bridge, err := velocityproxy.NewHTTPBridge(velocityproxy.HTTPBridgeConfig{BaseURL: api.URL, TokenRef: ref, ProxyInstanceID: "staging"}, privateCredentials{ref: []byte(token)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Bridge = bridge
	for range 2 {
		if err := w.publish(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if writes.Load() != 1 || w.pinned.guest != s.guest {
		t.Fatal("missing or repeated registration after ambiguous reply")
	}
}

func TestVelocityRouteRefusesRemoteBridge(t *testing.T) {
	bridge, err := velocityproxy.NewHTTPBridge(velocityproxy.HTTPBridgeConfig{
		BaseURL: "https://192.0.2.1", TokenRef: "systemd-credential://unused", ProxyInstanceID: "other-host",
	}, privateCredentials{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// No credentials are available. The bridge must be refused before I/O.
	w := wakePublisher{VelocityRoute: VelocityRoute{Bridge: bridge}}
	if err := w.publish(t.Context()); err == nil || err.Error() != "Velocity wake requires a numeric loopback bridge" {
		t.Fatalf("off-host bridge: %v", err)
	}
}
