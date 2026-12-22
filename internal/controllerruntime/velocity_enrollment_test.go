package controllerruntime

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/velocityproxy"
	"github.com/amibamae/gameserver-controller/internal/vultrhosting"
)

var enrollmentKey = "gsc-" + strings.Repeat("a", 64)

const enrolledURI = "gsc://staging/hosting.reference/reference-paper/backup-1/"

func issueGuest(t *testing.T, ca bridgeTestCA, ip, uri string, until time.Time) []byte {
	t.Helper()
	der, _ := guestKeyPair(t, ca, ip, uri, until)
	return der
}

func guestKeyPair(t *testing.T, ca bridgeTestCA, ip, uri string, until time.Time) ([]byte, []byte) {
	t.Helper()
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := url.Parse(uri)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(7), NotBefore: time.Now().Add(-time.Hour), NotAfter: until,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP(ip)}, URIs: []*url.URL{identity}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca.certificate, public, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return der, bridgeTestPEM("PRIVATE KEY", privateDER)
}

func TestVelocityGuestEnrollment(t *testing.T) {
	ca := newBridgeTestCA(t, "staging")
	other := newBridgeTestCA(t, "foreign")
	creds := privateCredentials{"issuer": ca.pem}
	now := time.Now()
	uri := enrolledURI + enrollmentKey + "/" + referenceReplacement
	valid := issueGuest(t, ca, "10.0.0.7", uri, now.Add(time.Hour))
	const identity = "guest certificate does not identify the selected VM"
	const invalid = "guest certificate authentication failed"
	const public = "guest certificate requires a private relay IP"
	for _, tc := range []struct {
		name string
		der  []byte
		want string
	}{
		{"absent", nil, "guest enrollment unavailable"},
		{"oversized", make([]byte, 65537), "guest enrollment unavailable"},
		{"two leaves", append(append([]byte{}, valid...), valid...), "invalid guest enrollment certificate"},
		{"untrusted", issueGuest(t, other, "10.0.0.7", uri, now.Add(time.Hour)), invalid},
		{"expired", issueGuest(t, ca, "10.0.0.7", uri, now.Add(-time.Second)), invalid},
		{"different VM", issueGuest(t, ca, "10.0.0.7", uri+"-other", now.Add(time.Hour)), identity},
		{"different backup", issueGuest(t, ca, "10.0.0.7", strings.Replace(uri, "backup-1", "backup-2", 1), now.Add(time.Hour)), identity},
		{"public", issueGuest(t, ca, "192.0.2.4", uri, now.Add(time.Hour)), public},
		{"loopback", issueGuest(t, ca, "::1", uri, now.Add(time.Hour)), public},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "guest.der")
			if tc.der != nil {
				if err := os.WriteFile(path, tc.der, 0600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := velocityproxy.EnrollPrivatePeer(path, uri, 25566, "issuer", creds)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}

// No fallback to a network transport. Require an authenticated inventory GET.
type enrollmentTransport struct {
	t       *testing.T
	entries []string
	total   int
}

func (s *enrollmentTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != "GET" || r.URL.Path != "/v2/instances" || r.Header.Get("Authorization") != "Bearer synthetic-read" {
		s.t.Fatal("unexpected inventory request")
	}
	body := fmt.Sprintf(`{"instances":[%s],"meta":{"total":%d,"links":{"next":""}}}`, strings.Join(s.entries, ","), s.total)
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestVelocityEnrolledInventory(t *testing.T) {
	ca := newBridgeTestCA(t, "staging")
	path := filepath.Join(t.TempDir(), "guest.der")
	creds := privateCredentials{"issuer": ca.pem, "inventory": []byte("synthetic-read")}
	b := wakeBinding{VelocityWakeSettings: VelocityWakeSettings{ServerID: referenceServer, BackupID: "backup-1", EnrollmentPath: path, RelayPort: 25566},
		hosting: referenceHosting, tls: velocityproxy.BridgeTLSCredentials{ServerCARef: "issuer"}}
	transport := &enrollmentTransport{t: t}
	reader, err := vultrhosting.New(vultrhosting.Config{AdapterID: "inventory", EnvironmentID: "staging", APITokenRef: "inventory"}, "1.0.0", creds, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	publisher, state := scriptedPublisher(t, testRoute(creds, b.BackupID), velocityproxy.PrivatePeer{}, "op-enrolled")
	publisher.Lookup = b.lookup(reader, creds)
	state.reservation.ResourceKey = enrollmentKey
	active := fmt.Sprintf(`{"id":%q,"label":%q,"status":"active","power_status":"running","server_status":"ok","main_ip":"192.0.2.7"}`, referenceReplacement, enrollmentKey)
	other := strings.Replace(active, referenceReplacement, "other", 1)
	transport.entries = []string{active}
	transport.total = 1
	for _, ip := range []string{"10.22.0.7", "fd00::7"} {
		der := issueGuest(t, ca, ip, enrolledURI+enrollmentKey+"/"+referenceReplacement, time.Now().Add(time.Hour))
		if err := os.WriteFile(path, der, 0600); err != nil {
			t.Fatal(err)
		}
		proof, err := publisher.prove(t.Context(), "op-enrolled")
		if err != nil {
			t.Fatal(err)
		}
		want := velocityproxy.PrivatePeer{Address: netip.AddrPortFrom(netip.MustParseAddr(ip), 25566), LeafSHA256: sha256.Sum256(der)}
		if proof.guest.Peer != want || proof.guest.Instance != state.guest.Instance {
			t.Fatal("did not pin the signed private endpoint and creator identity")
		}
	}
	const missing = "Vultr inventory requires exactly one active resource match"
	for _, tc := range []struct {
		name    string
		entries []string
		total   int
		want    string
	}{
		{"no VM", nil, 0, missing},
		{"stopped", []string{strings.Replace(active, "running", "stopped", 1)}, 1, missing},
		{"duplicate label", []string{active, other}, 2, missing},
		{"incomplete inventory", []string{active}, 2, "Vultr inventory lookup failed; matches are unknown"},
		{"changed label owner", []string{other}, 1, "guest certificate does not identify the selected VM"},
	} {
		transport.entries, transport.total = tc.entries, tc.total
		_, err := publisher.prove(t.Context(), "op-enrolled")
		if err == nil || err.Error() != tc.want {
			t.Fatalf("%s got %v, want %s", tc.name, err, tc.want)
		}
	}
}
