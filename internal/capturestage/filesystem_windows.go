package capturestage

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"github.com/amibamae/gameserver-controller/internal/winfileacl"
	"golang.org/x/sys/windows"
)

func mkdirCaptureRoot(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	sd, err := captureRootSecurityDescriptor()
	if err != nil {
		return err
	}
	var attr windows.SecurityAttributes
	attr.Length = uint32(unsafe.Sizeof(attr))
	attr.SecurityDescriptor = sd
	err = windows.CreateDirectory(name, &attr)
	runtime.KeepAlive(sd)
	if errors.Is(err, os.ErrExist) {
		return nil // New separately inspects an existing root; never repair its ACL.
	}
	return err
}

func captureRootSecurityDescriptor() (*windows.SECURITY_DESCRIPTOR, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	// Container and object inheritance keep stage directories, receipts and
	// data private as soon as they are created, not just after publication.
	return windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
}

func privateDirectory(path string) bool {
	dir, err := openPrivateCaptureDirectory(path, windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return false
	}
	_ = dir.Close() // inspection only
	return true
}

func openPrivateCaptureDirectory(path string, access uint32) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	const flags = windows.FILE_FLAG_BACKUP_SEMANTICS | windows.FILE_FLAG_OPEN_REPARSE_POINT
	handle, err := windows.CreateFile(name, access|windows.READ_CONTROL, share, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(handle), path)
	if err := verifyCaptureDirectoryHandle(dir, handle); err != nil {
		_ = dir.Close()
		return nil, err
	}
	return dir, nil
}

func verifyCaptureDirectoryHandle(dir *os.File, handle windows.Handle) error {
	var info windows.ByHandleFileInformation
	err := windows.GetFileInformationByHandle(handle, &info)
	if err != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return ErrInvalid
	}
	return winfileacl.Check(dir, winfileacl.Private)
}

func syncDir(path string) error {
	// FlushFileBuffers needs a write-capable handle on Windows. Opening a
	// directory with os.Open only gives read access and cannot flush it.
	dir, err := openPrivateCaptureDirectory(path, windows.GENERIC_WRITE)
	if err != nil {
		return err
	}
	defer dir.Close() // report the durability error from FlushFileBuffers
	return windows.FlushFileBuffers(windows.Handle(dir.Fd()))
}

func privateCaptureMode(os.FileMode) bool {
	return true // the opened file is checked using its ACL below
}

func privateCaptureHandle(file *os.File) bool {
	return winfileacl.Check(file, winfileacl.Private) == nil
}
