package velocityproxy

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"time"
)

// PrivatePeer is provisioned independently of Velocity and management.
// Pin the issuing inventory's exact leaf, in addition to verifying its CA and IP SAN.
type PrivatePeer struct {
	Address    netip.AddrPort
	LeafSHA256 [32]byte
}

const paperALPN = "gsc-private-paper/1"
const privateTimeout = 3 * time.Second

func privateAddress(addr netip.AddrPort) bool {
	ip := addr.Addr()
	if addr.Port() == 0 || ip.Zone() != "" || ip.Is4In6() {
		return false
	}
	return ip.IsPrivate() || ip.IsLoopback()
}

// Open authenticates the VM before registration and again for every stream.
// The peer must confirm client authentication before any Minecraft bytes flow.
func (p PrivatePeer) Open(ctx context.Context, refs BridgeTLSCredentials, credentials CredentialResolver) (net.Conn, error) {
	if !privateAddress(p.Address) || p.LeafSHA256 == [32]byte{} || credentials == nil {
		return nil, errors.New("invalid private Paper peer")
	}
	pair, err := bridgeClientKeyPair(refs, credentials)
	if err != nil {
		return nil, err
	}
	roots, err := bridgeServerRoots(refs.ServerCARef, credentials)
	if err != nil {
		return nil, err
	}
	config := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, NextProtos: []string{paperALPN}, VerifyConnection: p.verify}
	dial := bridgeTLSDialer(config, pair, privateTimeout)
	conn, err := dial(ctx, "tcp", p.Address.String())
	if err != nil {
		return nil, errors.New("private Paper authentication failed")
	}
	if !confirmed(ctx, conn) {
		conn.Close()
		return nil, errors.New("private Paper peer did not confirm mutual authentication")
	}
	return conn, nil
}

func (p PrivatePeer) verify(s tls.ConnectionState) error {
	if s.NegotiatedProtocol != paperALPN || sha256.Sum256(s.PeerCertificates[0].Raw) != p.LeafSHA256 {
		return errors.New("unexpected private Paper identity")
	}
	return nil
}

func confirmed(ctx context.Context, conn net.Conn) bool {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	var ack [1]byte
	if conn.SetReadDeadline(time.Now().Add(privateTimeout)) != nil {
		return false
	}
	_, err := io.ReadFull(conn, ack[:])
	return err == nil && ack[0] == 1 && ctx.Err() == nil && conn.SetReadDeadline(time.Time{}) == nil
}

// PaperRelay runs on the isolated guest. Its dedicated client CA authorizes
// only the controller. Neither the peer nor the stream chooses a destination.
type PaperRelay struct {
	tlsConfig *tls.Config
	local     netip.AddrPort
}

func NewPaperRelay(local netip.AddrPort, certRef, keyRef, controllerCARef string, credentials CredentialResolver) (*PaperRelay, error) {
	if !privateAddress(local) || !local.Addr().IsLoopback() || credentials == nil {
		return nil, errors.New("private Paper relay needs a fixed loopback backend and credentials")
	}
	pair, err := bridgeClientKeyPair(BridgeTLSCredentials{ClientCertRef: certRef, ClientKeyRef: keyRef}, credentials)
	if err != nil {
		return nil, err
	}
	roots, err := bridgeServerRoots(controllerCARef, credentials)
	if err != nil {
		return nil, err
	}
	return &PaperRelay{local: local, tlsConfig: &tls.Config{
		MinVersion: tls.VersionTLS13, NextProtos: []string{paperALPN}, Certificates: []tls.Certificate{pair},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, SessionTicketsDisabled: true,
	}}, nil
}

// Handle owns one accepted socket. A preflight closes after the acknowledgement
// without contacting Paper. Only a stream with a start byte opens a connection.
func (p *PaperRelay) Handle(ctx context.Context, raw *net.TCPConn) error {
	defer raw.Close()
	if !privateAddress(raw.LocalAddr().(*net.TCPAddr).AddrPort()) || !privateAddress(raw.RemoteAddr().(*net.TCPAddr).AddrPort()) {
		return errors.New("private Paper relay refuses non-private connections")
	}
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	conn := tls.Server(raw, p.tlsConfig)
	if err := confirmController(ctx, conn); err != nil {
		return err
	}
	backend, err := (&net.Dialer{Timeout: privateTimeout}).DialContext(ctx, "tcp", p.local.String())
	if err != nil {
		return err
	}
	defer backend.Close()
	relay(ctx, conn, backend)
	return nil
}

func confirmController(ctx context.Context, conn *tls.Conn) error {
	if err := conn.SetDeadline(time.Now().Add(privateTimeout)); err != nil {
		return err
	}
	if conn.HandshakeContext(ctx) != nil || conn.ConnectionState().NegotiatedProtocol != paperALPN {
		return errors.New("private Paper controller authentication failed")
	}
	if _, err := conn.Write([]byte{1}); err != nil {
		return err
	}
	var start [1]byte
	if _, err := io.ReadFull(conn, start[:]); err != nil {
		return err
	}
	if start[0] != 1 {
		return errors.New("invalid private Paper stream")
	}
	return conn.SetDeadline(time.Time{})
}

// ForwardPaper switches a confirmed private connection from preflight to data.
func ForwardPaper(ctx context.Context, local, peer net.Conn) {
	if ctx.Err() != nil || peer.SetWriteDeadline(time.Now().Add(privateTimeout)) != nil {
		return
	}
	if _, err := peer.Write([]byte{1}); err != nil {
		return
	}
	if peer.SetWriteDeadline(time.Time{}) != nil {
		return
	}
	relay(ctx, local, peer)
}

func relay(ctx context.Context, a, b net.Conn) {
	closeBoth := func() { a.Close(); b.Close() }
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	done := make(chan struct{})
	go func() { defer close(done); _, _ = io.Copy(a, b); closeBoth() }()
	_, _ = io.Copy(b, a)
	closeBoth()
	<-done
}
