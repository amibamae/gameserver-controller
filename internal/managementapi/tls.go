package managementapi

import (
	"crypto/tls"
	"errors"
	"fmt"
	"os"
)

// LoadTLSConfig loads a server certificate for the management listener and
// rejects private keys that do not satisfy the host permission policy.
// TLS 1.2 is the minimum supported protocol version.
func LoadTLSConfig(certificateFile, privateKeyFile string) (*tls.Config, error) {
	if err := validateTLSFilePaths(certificateFile, privateKeyFile); err != nil {
		return nil, err
	}
	certificate, err := loadManagementKeyPair(certificateFile, privateKeyFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{certificate},
	}, nil
}

func validateTLSFilePaths(certificateFile, privateKeyFile string) error {
	if certificateFile == "" || privateKeyFile == "" || certificateFile == privateKeyFile {
		return errors.New("distinct TLS certificate and private-key files are required")
	}
	for _, path := range []string{certificateFile, privateKeyFile} {
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("inspect TLS file: %w", err)
		}
		if !info.Mode().IsRegular() {
			return errors.New("TLS certificate and key must be regular files")
		}
	}
	return nil
}
