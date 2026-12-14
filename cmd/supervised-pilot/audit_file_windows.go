package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"github.com/amibamae/gameserver-controller/internal/winfileacl"
	"golang.org/x/sys/windows"
)

func openPrivateAuditFile(path string) (*os.File, error) {
	if err := checkWindowsAuditDirectory(filepath.Dir(path)); err != nil {
		return nil, err
	}
	file, err := openWindowsAppendOnly(path)
	if err != nil {
		return nil, err
	}
	if err := checkWindowsAuditFile(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func checkWindowsAuditDirectory(path string) error {
	before, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !before.IsDir() {
		return errors.New("audit directory must be a real directory")
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close() // inspection only
	opened, err := dir.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return errors.New("audit directory changed before inspection")
	}
	return winfileacl.Check(dir, winfileacl.TrustedWrites)
}

func openWindowsAppendOnly(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	sd, err := windowsAuditDescriptor()
	if err != nil {
		return nil, err
	}
	var attrs windows.SecurityAttributes
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	attrs.SecurityDescriptor = sd
	// Like Go's O_APPEND on Windows, omit FILE_WRITE_DATA so a write cannot
	// overwrite earlier audit records. A descriptor applies only on creation.
	const access = windows.FILE_APPEND_DATA | windows.FILE_WRITE_ATTRIBUTES | windows.FILE_WRITE_EA | windows.READ_CONTROL | windows.SYNCHRONIZE
	handle, err := windows.CreateFile(name, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, &attrs,
		windows.OPEN_ALWAYS, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_ATTRIBUTE_NORMAL, 0)
	runtime.KeepAlive(sd)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

func windowsAuditDescriptor() (*windows.SECURITY_DESCRIPTOR, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FA;;;SY)(A;;FA;;;BA)")
}

func checkWindowsAuditFile(file *os.File) error {
	var info windows.ByHandleFileInformation
	err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info)
	runtime.KeepAlive(file)
	if err != nil || info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		return errors.New("audit file must be a real regular file")
	}
	return winfileacl.Check(file, winfileacl.Private)
}
