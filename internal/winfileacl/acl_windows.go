// Package winfileacl validates filesystem ACLs on an already opened Windows
// handle. It does not change permissions or interpret unsupported ACE types.
package winfileacl

import (
	"errors"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

type Policy uint8

const (
	// Private permits access only to the current process account, Local
	// System, and the built-in administrators group.
	Private Policy = iota
	// TrustedWrites permits others to read or execute, but not change,
	// delete, or take control of the file.
	TrustedWrites
)

var ErrUnsafe = errors.New("file ACL does not satisfy the Windows permission policy")

// Check verifies owner and ordinary access entries without reopening a path.
func Check(file *os.File, policy Policy) error {
	if file == nil || !validPolicy(policy) {
		return ErrUnsafe
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		return ErrUnsafe
	}
	sd, err := readDescriptor(file)
	if err != nil {
		return err
	}
	defer runtime.KeepAlive(sd)
	owner, _, err := sd.Owner()
	if err != nil || !trustedPrincipal(owner, user.User.Sid) {
		return ErrUnsafe
	}
	return checkDACL(sd, user.User.Sid, policy)
}

func readDescriptor(file *os.File) (*windows.SECURITY_DESCRIPTOR, error) {
	sd, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	runtime.KeepAlive(file)
	if err != nil || sd == nil || !sd.IsValid() {
		return nil, ErrUnsafe
	}
	return sd, nil
}

func validPolicy(policy Policy) bool {
	return policy == Private || policy == TrustedWrites
}

func checkDACL(sd *windows.SECURITY_DESCRIPTOR, user *windows.SID, policy Policy) error {
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount == 0 {
		return ErrUnsafe
	}
	for index := uint16(0); index < acl.AceCount; index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, uint32(index), &ace); err != nil || !permittedACE(ace, user, policy) {
			return ErrUnsafe
		}
	}
	return nil
}

func permittedACE(ace *windows.ACCESS_ALLOWED_ACE, user *windows.SID, policy Policy) bool {
	if ace == nil {
		return false
	}
	switch ace.Header.AceType {
	case windows.ACCESS_DENIED_ACE_TYPE:
		return true // a plain deny cannot grant access
	case windows.ACCESS_ALLOWED_ACE_TYPE:
		return permittedGrant(ace, user, policy)
	default:
		return false // do not interpret conditional or object-specific grants
	}
}

func permittedGrant(ace *windows.ACCESS_ALLOWED_ACE, user *windows.SID, policy Policy) bool {
	// A basic SID is at least eight bytes, plus the eight-byte ACE prefix.
	if ace.Header.AceSize < 16 {
		return false
	}
	sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
	if !sid.IsValid() {
		return false
	}
	if trustedPrincipal(sid, user) {
		return true
	}
	const readExecute = windows.ACCESS_MASK(windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE | windows.GENERIC_READ | windows.GENERIC_EXECUTE)
	return policy == TrustedWrites && ace.Mask&^readExecute == 0
}

func trustedPrincipal(sid, user *windows.SID) bool {
	if sid == nil || !sid.IsValid() {
		return false
	}
	return sid.Equals(user) || sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid)
}
