package velocityproxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"time"
)

// BridgeTLSCredentials names the controller identity and bridge trust
// bundle in the controller's systemd credential directory.
type BridgeTLSCredentials struct {
	ClientCertRef string
	ClientKeyRef  string
	ServerCARef   string
}

// NewMutualTLSClient loads only the configured identity and bridge trust.
// It performs no network I/O. The bridge URL supplies the verified peer name.
func NewMutualTLSClient(refs BridgeTLSCredentials, credentials CredentialResolver, timeout time.Duration) (*http.Client, error) {
	if credentials == nil {
		return nil, errors.New("Velocity bridge TLS needs a credential resolver")
	}
	pair, err := bridgeClientKeyPair(refs, credentials)
	if err != nil {
		return nil, err
	}
	roots, err := bridgeServerRoots(refs.ServerCARef, credentials)
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = defaultBridgeTimeout
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	transport := &http.Transport{
		DialTLSContext:  bridgeTLSDialer(config, pair, timeout),
		IdleConnTimeout: 90 * time.Second,
	}
	return &http.Client{Transport: transport}, nil
}

func bridgeClientKeyPair(refs BridgeTLSCredentials, credentials CredentialResolver) (tls.Certificate, error) {
	var pair tls.Certificate
	err := credentials.WithCredential(refs.ClientCertRef, func(cert []byte) error {
		return credentials.WithCredential(refs.ClientKeyRef, func(key []byte) error {
			result, err := tls.X509KeyPair(cert, key)
			pair = result
			return err
		})
	})
	if err != nil {
		return tls.Certificate{}, errors.New("Velocity bridge client certificate and key are unavailable or invalid")
	}
	return pair, nil
}

func bridgeServerRoots(reference string, credentials CredentialResolver) (*x509.CertPool, error) {
	roots := x509.NewCertPool()
	err := credentials.WithCredential(reference, func(bundle []byte) error {
		if !roots.AppendCertsFromPEM(bundle) {
			return errors.New("no bridge server certificates in CA bundle")
		}
		return nil
	})
	if err != nil {
		return nil, errors.New("Velocity bridge server CA bundle is unavailable or invalid")
	}
	return roots, nil
}

func bridgeTLSDialer(base *tls.Config, pair tls.Certificate, timeout time.Duration) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		// The transport may finish dialing after the HTTP request has timed out.
		// Bound the underlying connection and handshake independently.
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		config := base.Clone()
		clientCertificateRequested := false
		config.GetClientCertificate = func(request *tls.CertificateRequestInfo) (*tls.Certificate, error) {
			if err := request.SupportsCertificate(&pair); err != nil {
				return nil, err
			}
			clientCertificateRequested = true
			return &pair, nil
		}
		dialer := tls.Dialer{Config: config}
		conn, err := dialer.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		// Finish the handshake before HTTP can send the bearer token. A
		// TLS-only peer that never requests the client identity is refused.
		if !clientCertificateRequested {
			return nil, errors.Join(errors.New("Velocity bridge did not request a client certificate"), conn.Close())
		}
		return conn, nil
	}
}
