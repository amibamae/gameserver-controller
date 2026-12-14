//go:build !windows

package managementapi

import (
	"crypto/tls"
	"errors"
	"fmt"
	"os"
)

func loadManagementKeyPair(certificateFile, privateKeyFile string) (tls.Certificate, error) {
	keyInfo, err := os.Stat(privateKeyFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("inspect TLS private key: %w", err)
	}
	if keyInfo.Mode().Perm()&0o037 != 0 {
		return tls.Certificate{}, errors.New("TLS private key permissions must deny group write/execute and all other-user access")
	}
	certificate, err := tls.LoadX509KeyPair(certificateFile, privateKeyFile)
	if err != nil {
		return tls.Certificate{}, errors.New("load management TLS certificate and private key")
	}
	return certificate, nil
}
