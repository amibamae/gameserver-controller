package controllerruntime

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/config"
)

type bridgeMTLSCase struct {
	wantReachable   bool
	name            string
	serverAuth      tls.ClientAuthType
	wrongServerName bool
	untrustedServer bool
	untrustedClient bool
}

func TestVelocityBridgeMTLSOnBothLoopbackFamilies(t *testing.T) {
	families := map[string]string{"tcp4": "127.0.0.1", "tcp6": "::1"}
	cases := []bridgeMTLSCase{
		{name: "mutual TLS", serverAuth: tls.RequireAndVerifyClientCert, wantReachable: true},
		{name: "TLS without client request", serverAuth: tls.NoClientCert},
		{name: "untrusted bridge", serverAuth: tls.RequireAndVerifyClientCert, untrustedServer: true},
		{name: "wrong bridge address", serverAuth: tls.RequireAndVerifyClientCert, wrongServerName: true},
		{name: "untrusted controller", serverAuth: tls.RequireAndVerifyClientCert, untrustedClient: true},
	}
	for network, address := range families {
		t.Run(network, func(t *testing.T) {
			for _, test := range cases {
				t.Run(test.name, func(t *testing.T) {
					testVelocityBridgeMTLS(t, network, address, test)
				})
			}
		})
	}
}

func testVelocityBridgeMTLS(t *testing.T, network, address string, test bridgeMTLSCase) {
	t.Helper()
	listener, err := net.Listen(network, net.JoinHostPort(address, "0"))
	if err != nil {
		t.Fatal(err)
	}
	proxy := &fakeBridge{instanceID: "proxy-staging-1"}
	var requests atomic.Int32
	tlsConfig, files := bridgeMTLSFixture(t, address, test)
	server := &httptest.Server{
		Listener: listener, TLS: tlsConfig, Config: &http.Server{
			ErrorLog: log.New(io.Discard, "", 0),
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				proxy.ServeHTTP(w, r)
			}),
		},
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	_, configPath, directory := integrationFixture(t, server.URL, true)
	value := loadBridgeTLSFixture(t, configPath, directory, files)

	controller, err := buildIntegration(t, value, configPath, directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := controller.Close(); err != nil {
			t.Error(err)
		}
	})
	got := requests.Load()
	unreachable := controller.UnreachableProxies()
	if test.wantReachable {
		if got != 1 || len(unreachable) != 0 {
			t.Fatalf("verified bridge requests = %d, unreachable = %v", got, unreachable)
		}
	} else if got != 0 || len(unreachable) != 1 || unreachable[0] != "integration.velocity" {
		t.Fatalf("unverified bridge got %d HTTP requests, unreachable = %v", got, unreachable)
	}
}

func TestOffHostVelocityBridgeRequiresTLSReferencesWithoutReadingThem(t *testing.T) {
	for _, host := range []string{"192.0.2.1", "[2001:db8::1]"} {
		t.Run(host, func(t *testing.T) {
			value, _, _ := integrationFixture(t, "http://127.0.0.1:25580", true)
			profile := value.Adapters[4]
			settings, ok := config.SettingsOf[*VelocitySettings](profile)
			if !ok {
				t.Fatal("fixture has no Velocity settings")
			}
			settings.BridgeURL = "https://" + host + ":25580"
			if err := Validate(value); err == nil || !strings.Contains(err.Error(), "off-host Velocity bridge requires") {
				t.Fatalf("validate missing mutual TLS credentials = %v", err)
			}
			profile.SecretRefs[velocityBridgeCertSecret] = bridgeTestCredential(velocityBridgeCertSecret)
			if err := Validate(value); err == nil || !strings.Contains(err.Error(), "must define exactly bridge_token, bridge_client_cert, bridge_client_key and bridge_server_ca") {
				t.Fatalf("validate incomplete mutual TLS credentials = %v", err)
			}
			profile.SecretRefs[velocityBridgeKeySecret] = bridgeTestCredential(velocityBridgeKeySecret)
			profile.SecretRefs[velocityBridgeCASecret] = bridgeTestCredential(velocityBridgeCASecret)
			if err := Validate(value); err != nil {
				t.Fatalf("validation attempted to use the missing credential files: %v", err)
			}
			profile.SecretRefs[velocityBridgeKeySecret] = profile.SecretRefs[velocityBridgeTokenSecret]
			if err := Validate(value); err == nil || !strings.Contains(err.Error(), "must use distinct credentials") {
				t.Fatalf("validate shared client key and token = %v", err)
			}
		})
	}
}

func TestVelocityBridgeTLSClosesStalledHandshake(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	if err := listener.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, configPath, directory := integrationFixture(t, "https://"+listener.Addr().String(), true)
	_, files := bridgeMTLSFixture(t, "127.0.0.1", bridgeMTLSCase{})
	value := loadBridgeTLSFixture(t, configPath, directory, files)
	settings, ok := config.SettingsOf[*VelocitySettings](value.Adapters[4])
	if !ok {
		t.Fatal("fixture has no Velocity settings")
	}
	settings.Timeout = "1s"

	controller, err := buildIntegration(t, value, configPath, directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := controller.Close(); err != nil {
			t.Error(err)
		}
	})
	if got := controller.UnreachableProxies(); len(got) != 1 || got[0] != "integration.velocity" {
		t.Fatalf("bridge with a stalled handshake is not marked unreachable: %v", got)
	}
	requireClosedBridgeHandshake(t, listener)
}

func requireClosedBridgeHandshake(t *testing.T, listener *net.TCPListener) {
	t.Helper()
	conn, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// The peer reads the TLS ClientHello and sends nothing back. The
	// controller must close the socket at its configured timeout.
	if n, err := io.Copy(io.Discard, conn); err != nil || n == 0 {
		t.Fatalf("stalled handshake did not close after sending the ClientHello: %d bytes, %v", n, err)
	}
}

type bridgeTestCA struct {
	certificate *x509.Certificate
	key         ed25519.PrivateKey
	pem         []byte
}

func bridgeMTLSFixture(t *testing.T, host string, test bridgeMTLSCase) (*tls.Config, map[string][]byte) {
	t.Helper()
	serverCA, clientCA := newBridgeTestCA(t, "bridge"), newBridgeTestCA(t, "controller")
	otherCA := newBridgeTestCA(t, "untrusted")
	serverIP := net.ParseIP(host)
	if test.wrongServerName {
		serverIP = net.IPv4(192, 0, 2, 1)
	}
	serverCert, serverKey := serverCA.issue(t, x509.ExtKeyUsageServerAuth, serverIP)
	identity, err := tls.X509KeyPair(serverCert, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	clientRoots := x509.NewCertPool()
	clientRoots.AddCert(clientCA.certificate)
	if test.untrustedClient {
		clientCA = otherCA
	}
	clientCert, clientKey := clientCA.issue(t, x509.ExtKeyUsageClientAuth, nil)
	if test.untrustedServer {
		serverCA = otherCA
	}
	config := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{identity},
		ClientAuth:   test.serverAuth,
		ClientCAs:    clientRoots,
	}
	files := map[string][]byte{
		velocityBridgeCertSecret: clientCert,
		velocityBridgeKeySecret:  clientKey,
		velocityBridgeCASecret:   serverCA.pem,
	}
	return config, files
}

func newBridgeTestCA(t *testing.T, name string) bridgeTestCA {
	t.Helper()
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	template.Subject.CommonName = name
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return bridgeTestCA{certificate: certificate, key: key, pem: bridgeTestPEM("CERTIFICATE", der)}
}

func (ca bridgeTestCA) issue(t *testing.T, use x509.ExtKeyUsage, address net.IP) ([]byte, []byte) {
	t.Helper()
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{use},
	}
	if address != nil {
		template.IPAddresses = []net.IP{address}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.certificate, public, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return bridgeTestPEM("CERTIFICATE", der), bridgeTestPEM("PRIVATE KEY", privateDER)
}

func bridgeTestPEM(kind string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})
}

func bridgeTestCredential(name string) config.SecretReference {
	return config.SecretReference{SecretRef: "systemd-credential://" + name, Purpose: "synthetic bridge TLS fixture"}
}

func loadBridgeTLSFixture(t *testing.T, configPath, directory string, files map[string][]byte) config.Config {
	t.Helper()
	var tlsYAML strings.Builder
	for _, name := range []string{velocityBridgeCertSecret, velocityBridgeKeySecret, velocityBridgeCASecret} {
		if err := os.WriteFile(filepath.Join(directory, name), files[name], 0o600); err != nil {
			t.Fatal(err)
		}
		ref := bridgeTestCredential(name)
		fmt.Fprintf(&tlsYAML, "      %s:\n        secret_ref: %s\n        purpose: %s\n", name, ref.SecretRef, ref.Purpose)
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	fixture := strings.Replace(string(raw), "    velocity:\n", tlsYAML.String()+"    velocity:\n", 1)
	if err := os.WriteFile(configPath, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	value, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	return value
}
