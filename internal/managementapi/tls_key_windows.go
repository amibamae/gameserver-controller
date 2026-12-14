package managementapi

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/amibamae/gameserver-controller/internal/winfileacl"
)

var errWindowsTLSKeyACL = errors.New("TLS private key must have a Windows ACL limited to the controller account, Local System, and Administrators")

// Inspect and read the same opened key file. A later path replacement must
// not make the loader read bytes that were not checked.
func loadManagementKeyPair(certificateFile, privateKeyFile string) (tls.Certificate, error) {
	key, err := os.Open(privateKeyFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("inspect TLS private key: %w", err)
	}
	defer key.Close() // read-only handle
	info, err := key.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return tls.Certificate{}, errors.New("TLS certificate and key must be regular files")
	}
	if err := winfileacl.Check(key, winfileacl.Private); err != nil {
		return tls.Certificate{}, errWindowsTLSKeyACL
	}
	return readWindowsManagementKeyPair(certificateFile, key)
}

func readWindowsManagementKeyPair(certificateFile string, key *os.File) (tls.Certificate, error) {
	loadError := errors.New("load management TLS certificate and private key")
	cert, err := os.ReadFile(certificateFile)
	if err != nil {
		return tls.Certificate{}, loadError
	}
	private, err := io.ReadAll(key)
	if err != nil {
		return tls.Certificate{}, loadError
	}
	pair, err := tls.X509KeyPair(cert, private)
	if err != nil {
		return tls.Certificate{}, loadError
	}
	return pair, nil
}
