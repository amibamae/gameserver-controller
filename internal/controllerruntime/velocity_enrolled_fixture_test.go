package controllerruntime

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/velocityproxy"
	"github.com/amibamae/gameserver-controller/internal/vultrapi"
)

// This endpoint is a local HTTP CONNECT terminator. It has no dial or
// forwarding path. Only the isolated controller process trusts its test CA.
type inventoryStub struct {
	dir, token   string
	tls          *tls.Config
	url          string
	roots        *x509.CertPool
	observations chan string
	reads        atomic.Int32
}

func newInventoryStub(t *testing.T, dir string) *inventoryStub {
	t.Helper()
	ca := newBridgeTestCA(t, "offline inventory")
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	leaf := &x509.Certificate{SerialNumber: big.NewInt(4), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{"api.vultr.com"}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca.certificate, pub, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	writeWakeFile(t, dir, "inventory.pem", ca.pem)
	s := &inventoryStub{dir: dir, token: rand.Text(), observations: make(chan string, 2), roots: x509.NewCertPool(),
		tls: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}}
	s.roots.AddCert(ca.certificate)
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	s.url = server.URL
	return s
}

func (s *inventoryStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect || r.Host != "api.vultr.com:443" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	raw, buffer, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer raw.Close()
	if raw.SetDeadline(time.Now().Add(5*time.Second)) != nil {
		return
	}
	if _, err = buffer.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || buffer.Flush() != nil {
		return
	}
	conn := tls.Server(raw, s.tls)
	defer conn.Close()
	req, err := http.ReadRequest(bufio.NewReader(conn))
	if err != nil {
		return
	}
	defer req.Body.Close()
	s.reply(conn, req)
}

func (s *inventoryStub) reply(out io.Writer, r *http.Request) {
	if r.Method != "GET" || r.Host != "api.vultr.com" || r.URL.Path != "/v2/instances" || r.Header.Get("Authorization") != "Bearer "+s.token {
		return
	}
	var key string
	if err := referenceReadJSON(filepath.Join(s.dir, referenceVMLedger), &key); err != nil {
		return
	}
	ref, err := velocityInventory(s.dir, key)
	if err != nil {
		return
	}
	body := fmt.Sprintf(`{"instances":[{"id":%q,"label":%q,"status":"active","power_status":"running","server_status":"ok"}],"meta":{"total":1,"links":{"next":""}}}`, ref.ExternalID, key)
	if _, err := fmt.Fprintf(out, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(body), body); err != nil {
		return
	}
	s.reads.Add(1)
	select {
	case s.observations <- key:
	default:
	}
}

func TestVelocityOfflineInventoryTLS(t *testing.T) {
	dir := t.TempDir()
	stub := newInventoryStub(t, dir)
	for name, value := range map[string]string{referenceVMLedger: enrollmentKey, referenceVMReplaced: referenceReplacement} {
		if err := referenceWriteJSON(filepath.Join(dir, name), value); err != nil {
			t.Fatal(err)
		}
	}
	proxy, err := url.Parse(stub.url)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: stub.roots}}
	defer transport.CloseIdleConnections()
	client := vultrapi.NewClient(&http.Client{Transport: transport, Timeout: 3 * time.Second})
	instances, err := client.ListInstances(t.Context(), []byte(stub.token))
	if err != nil || len(instances) != 1 || instances[0].Label != enrollmentKey || instances[0].ID != referenceReplacement {
		t.Fatalf("offline inventory failed to read replacement: %v", err)
	}
	if _, err := client.ListInstances(t.Context(), []byte(rand.Text())); err == nil {
		t.Fatal("foreign inventory credential accepted")
	}
}

func writeWakeFile(t *testing.T, dir, name string, contents []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// EnrolledWake uses the ordinary reference store and child adapters. Only
// the initial synthetic lifecycle permits an explicitly approved destroy.
type EnrolledWake struct {
	f                      referenceFixture
	issuer, controller     bridgeTestCA
	inventory              *inventoryStub
	relay                  *net.TCPListener
	base                   string
	guest                  atomic.Pointer[velocityproxy.PaperRelay]
	connections, premature atomic.Int32
	beforeHandshake        atomic.Int32
}

func (m ManagementReferenceFixture) PrepareEnrolledWake(t *testing.T, ip string) (*EnrolledWake, *Runtime) {
	t.Helper()
	return m.prepareWake(t, ip, nil)
}

func (m ManagementReferenceFixture) prepareWake(t *testing.T, ip string, level []byte) (*EnrolledWake, *Runtime) {
	t.Helper()
	requireReferenceLocalStreams(t)
	f := m.f
	e := &EnrolledWake{f: f, issuer: newBridgeTestCA(t, "staging guest"), controller: newBridgeTestCA(t, "controller"),
		inventory: newInventoryStub(t, f.dir), relay: testTCP(t, ip), base: stagingWakeText(t, f, privateReferenceStreamRoot(t))}
	if level != nil {
		e.usePaperLevel(t, level)
	}
	go e.acceptRelay(t.Context())
	return e, f.openConfig(t, e.base+referenceAllowDestroyYAML)
}

type WakeCommand struct {
	Config string
	Env    []string
	Roots  *x509.CertPool
}

func (e *EnrolledWake) Command(t *testing.T, address, audience, bridge, token, backup string, port int) WakeCommand {
	t.Helper()
	f := e.f
	cert, key := e.controller.issue(t, x509.ExtKeyUsageClientAuth, nil)
	for name, data := range map[string][]byte{"cert": cert, "key": key, "issuer": e.issuer.pem, "reader": []byte(e.inventory.token), "bridge": []byte(token)} {
		writeWakeFile(t, f.credentials, name, data)
	}
	api := newBridgeTestCA(t, "loopback management")
	crt, priv := api.issue(t, x509.ExtKeyUsageServerAuth, net.ParseIP("127.0.0.1"))
	roots := x509.NewCertPool()
	roots.AddCert(api.certificate)
	management := fmt.Sprintf("controller:\n  management_api: {enabled: true, listen_address: %q, audience: %q, tls_certificate_file: %q, tls_private_key_file: %q}\n",
		address, audience, writeWakeFile(t, f.dir, "management.pem", crt), writeWakeFile(t, f.dir, "management.key", priv))
	adapters := fmt.Sprintf(wakeAdapters, "http://"+bridge, "staging-proxy", backup, filepath.Join(f.dir, "guest.der"), port, e.relay.Addr().(*net.TCPAddr).Port)
	text := withWakeAdapters(strings.Replace(e.base, "controller:\n", management, 1), adapters)
	f.load(t, text)
	return WakeCommand{Config: f.configPath, Roots: roots, Env: []string{"CREDENTIALS_DIRECTORY=" + f.credentials,
		"HTTPS_PROXY=" + e.inventory.url, "SSL_CERT_FILE=" + filepath.Join(f.dir, "inventory.pem")}}
}

// Two polls prove the first complete inventory without an enrollment did
// not publish a route. Issue only for the replacement from the create ledger.
func (e *EnrolledWake) Enroll(t *testing.T, backup, paper string) {
	t.Helper()
	key := e.observe(t)
	if key == "" || key != e.observe(t) {
		t.Fatal("inventory changed before enrollment")
	}
	if e.premature.Load() != 0 {
		t.Fatal("guest contacted before enrollment")
	}
	ip := e.relay.Addr().(*net.TCPAddr).IP.String()
	uri := "gsc://staging/" + referenceHosting + "/" + referenceServer + "/" + url.PathEscape(backup) + "/" + key + "/" + referenceReplacement
	der, priv := guestKeyPair(t, e.issuer, ip, uri, time.Now().Add(time.Hour))
	relay, err := velocityproxy.NewPaperRelay(netip.MustParseAddrPort(paper), "guest", "key", "ca", privateCredentials{
		"guest": bridgeTestPEM("CERTIFICATE", der), "key": priv, "ca": e.controller.pem})
	if err != nil {
		t.Fatal(err)
	}
	e.guest.Store(relay)
	path := writeWakeFile(t, e.f.dir, "pending.der", der)
	if err := os.Rename(path, filepath.Join(e.f.dir, "guest.der")); err != nil {
		t.Fatal(err)
	}
	t.Logf("enrolled guest=%s resource=%s", referenceReplacement, key)
}

func (e *EnrolledWake) observe(t *testing.T) string {
	t.Helper()
	select {
	case key := <-e.inventory.observations:
		return key
	case <-time.After(12 * time.Second):
		t.Fatal("no authenticated inventory read of the replacement VM")
	}
	return ""
}

func (e *EnrolledWake) acceptRelay(ctx context.Context) {
	for {
		raw, err := e.relay.AcceptTCP()
		if err != nil {
			return
		}
		relay := e.guest.Load()
		if relay == nil {
			e.premature.Add(1)
			raw.Close()
			continue
		}
		if e.connections.Add(1) == 1 {
			e.beforeHandshake.Store(e.inventory.reads.Load())
		}
		go relay.Handle(ctx, raw)
	}
}

func (e *EnrolledWake) Verify(t *testing.T) *Runtime {
	t.Helper()
	// Registration selects the peer once. All four handshakes must
	// recheck it. Do not count retries while waiting for enrollment.
	if reads := e.inventory.reads.Load() - e.beforeHandshake.Load(); reads != 4 {
		t.Fatalf("got %d inventory rechecks after the first relay accept, want 4", reads)
	}
	if e.premature.Load() != 0 || e.connections.Load() != 4 {
		t.Fatalf("relay accepted %d premature and %d enrolled connections, want only registration, ping and two players", e.premature.Load(), e.connections.Load())
	}
	t.Logf("inventory reads=%d relay connections=%d before enrollment=%d", e.inventory.reads.Load(), e.connections.Load(), e.premature.Load())
	return e.f.openConfig(t, e.base)
}
