package velocityproxy

import (
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"io"
	"net/netip"
	"os"
)

// ValidateRelayCredentials checks controller-side material before binding a
// listener. The short-lived guest leaf may arrive later, after provisioning.
func ValidateRelayCredentials(refs BridgeTLSCredentials, credentials CredentialResolver) error {
	if _, err := bridgeClientKeyPair(refs, credentials); err != nil {
		return err
	}
	_, err := bridgeServerRoots(refs.ServerCARef, credentials)
	return err
}

// EnrollPrivatePeer verifies an operator-delivered public DER certificate.
// Never dial a claimed address until its issuer and complete binding check out.
// PrivatePeer.Open separately proves possession of this exact leaf's key.
func EnrollPrivatePeer(path, identity string, port uint16, ca string, credentials CredentialResolver) (PrivatePeer, error) {
	leaf, err := readGuestLeaf(path)
	if err != nil {
		return PrivatePeer{}, err
	}
	if len(leaf.URIs) != 1 || leaf.URIs[0].String() != identity || len(leaf.IPAddresses) != 1 {
		return PrivatePeer{}, errors.New("guest certificate does not identify the selected VM")
	}
	addr, ok := netip.AddrFromSlice(leaf.IPAddresses[0])
	if !ok || !addr.IsPrivate() || addr.Is4In6() || port == 0 {
		return PrivatePeer{}, errors.New("guest certificate requires a private relay IP")
	}
	roots, err := bridgeServerRoots(ca, credentials)
	if err != nil {
		return PrivatePeer{}, err
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: addr.String()}); err != nil {
		return PrivatePeer{}, errors.New("guest certificate authentication failed")
	}
	return PrivatePeer{Address: netip.AddrPortFrom(addr, port), LeafSHA256: sha256.Sum256(leaf.Raw)}, nil
}

func readGuestLeaf(path string) (*x509.Certificate, error) {
	const limit = 64 << 10
	unavailable := errors.New("guest enrollment unavailable")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, unavailable
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, unavailable
	}
	defer file.Close()
	if current, err := file.Stat(); err != nil || !os.SameFile(info, current) {
		return nil, unavailable
	}
	der, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(der) > limit {
		return nil, unavailable
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil || leaf.IsCA || !serverOnly(leaf) {
		return nil, errors.New("invalid guest enrollment certificate")
	}
	return leaf, nil
}

func serverOnly(leaf *x509.Certificate) bool {
	return len(leaf.ExtKeyUsage) == 1 && leaf.ExtKeyUsage[0] == x509.ExtKeyUsageServerAuth && len(leaf.UnknownExtKeyUsage) == 0
}
