package controllerruntime

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/velocityproxy"
)

type privateCredentials map[string][]byte

func (c privateCredentials) WithCredential(ref string, use func([]byte) error) error {
	if len(c[ref]) == 0 {
		return errors.New("missing private fixture identity")
	}
	return use(c[ref])
}

func testTCP(t *testing.T, ip string) *net.TCPListener {
	t.Helper()
	l, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP(ip)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// Use separate ephemeral CAs for the guest and controller. Neither sees
// the other's key or the proxy management credential.
func privateFixture(t *testing.T, paper string) (velocityproxy.PrivatePeer, privateCredentials) {
	t.Helper()
	addr := netip.MustParseAddrPort(paper)
	host := addr.Addr().String()
	socket := testTCP(t, host)
	guest := newBridgeTestCA(t, "guest")
	controller := newBridgeTestCA(t, "controller")
	cert, key := guest.issue(t, x509.ExtKeyUsageServerAuth, net.ParseIP(host))
	leaf, _ := pem.Decode(cert)
	peer := velocityproxy.PrivatePeer{Address: socket.Addr().(*net.TCPAddr).AddrPort(), LeafSHA256: sha256.Sum256(leaf.Bytes)}
	relay, err := velocityproxy.NewPaperRelay(addr, "guest", "key", "ca", privateCredentials{"guest": cert, "key": key, "ca": controller.pem})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	go func() {
		for {
			raw, err := socket.AcceptTCP()
			if err != nil {
				return
			}
			go relay.Handle(ctx, raw)
		}
	}()
	crt, priv := controller.issue(t, x509.ExtKeyUsageClientAuth, nil)
	return peer, privateCredentials{"controller": crt, "key": priv, "ca": guest.pem}
}

func testRoute(creds privateCredentials, backup string) VelocityRoute {
	return VelocityRoute{ServerID: referenceServer, HostingAdapterID: referenceHosting, BackendID: "survival", BackupID: backup,
		TLS: velocityproxy.BridgeTLSCredentials{ClientCertRef: "controller", ClientKeyRef: "key", ServerCARef: "ca"}, Credentials: creds}
}

// PrivateWakeTest substitutes only the guest inventory and TLS provisioning
// on Linux. Scripted management cases also substitute the store.
type PrivateWakeTest struct {
	Controller         *Runtime
	Fixture            ManagementReferenceFixture
	Backup, ScriptedID string
	WrongPin           bool
}

func (p PrivateWakeTest) Start(t *testing.T, bridge *velocityproxy.HTTPBridge, paper string) string {
	t.Helper()
	listener := testTCP(t, "127.0.0.1")
	peer, creds := privateFixture(t, paper)
	if p.WrongPin {
		peer.LeafSHA256[0] ^= 1
	}
	route := testRoute(creds, p.Backup)
	route.Bridge = bridge
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	if p.Controller != nil {
		route.Lookup = func(_ context.Context, key string) (VelocityGuest, error) {
			ref, err := velocityInventory(p.Fixture.f.dir, key)
			return VelocityGuest{key, ref, peer}, err
		}
		go func() { done <- p.Controller.ServeVelocityWake(ctx, listener, route) }()
	} else {
		publisher, _ := scriptedPublisher(t, route, peer, p.ScriptedID)
		go func() { done <- publisher.serve(ctx, listener) }()
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("publisher stopped: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("publisher did not shut down")
		}
	})
	return listener.Addr().String()
}
