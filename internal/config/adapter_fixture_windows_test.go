package config

import (
	"testing"

	"golang.org/x/sys/windows"
)

func setAdapterFixtureAccess(t *testing.T, path string, writableByOthers bool) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	// Keep a read-only group grant even in the positive fixture; configuration
	// may be public to read but may only be writable by a trusted principal.
	extra := "(A;;FR;;;BU)"
	if writableByOthers {
		extra += "(A;;FW;;;WD)"
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FA;;;SY)(A;;FA;;;BA)" + extra)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatal("missing adapter test DACL", err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}
