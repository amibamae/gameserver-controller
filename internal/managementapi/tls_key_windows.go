package managementapi

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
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
	if err := checkWindowsTLSKeyACL(windows.Handle(key.Fd())); err != nil {
		return tls.Certificate{}, err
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

func checkWindowsTLSKeyACL(handle windows.Handle) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		return errWindowsTLSKeyACL
	}
	sd, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil || sd == nil || !sd.IsValid() {
		return errWindowsTLSKeyACL
	}
	defer runtime.KeepAlive(sd)
	owner, _, err := sd.Owner()
	if err != nil || !trustedWindowsTLSPrincipal(owner, user.User.Sid) {
		return errWindowsTLSKeyACL
	}
	return checkWindowsTLSKeyDACL(sd, user.User.Sid)
}

func checkWindowsTLSKeyDACL(sd *windows.SECURITY_DESCRIPTOR, user *windows.SID) error {
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount == 0 {
		return errWindowsTLSKeyACL
	}
	for index := uint16(0); index < acl.AceCount; index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, uint32(index), &ace); err != nil || !trustedWindowsTLSACE(ace, user) {
			return errWindowsTLSKeyACL
		}
	}
	return nil
}

func trustedWindowsTLSACE(ace *windows.ACCESS_ALLOWED_ACE, user *windows.SID) bool {
	if ace == nil {
		return false
	}
	switch ace.Header.AceType {
	case windows.ACCESS_DENIED_ACE_TYPE:
		return true // a plain deny cannot grant access
	case windows.ACCESS_ALLOWED_ACE_TYPE:
		// A basic SID is at least eight bytes, plus the eight-byte ACE prefix.
		if ace.Header.AceSize < 16 {
			return false
		}
		return trustedWindowsTLSPrincipal((*windows.SID)(unsafe.Pointer(&ace.SidStart)), user)
	default:
		return false // do not interpret conditional or object-specific grants
	}
}

func trustedWindowsTLSPrincipal(sid, user *windows.SID) bool {
	if sid == nil || !sid.IsValid() {
		return false
	}
	return sid.Equals(user) || sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid)
}
