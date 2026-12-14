package main

import (
	"errors"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/managementapi"
	"golang.org/x/sys/windows"
)

func protectTestManagementKey(t *testing.T, path string) {
	t.Helper()
	setTestManagementKeyDACL(t, path, "")
}

func setTestManagementKeyDACL(t *testing.T, path, extra string) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FA;;;SY)(A;;FA;;;BA)" + extra)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil || dacl == nil {
		t.Fatal(errors.New("test DACL missing"))
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsManagementTLSRefusesBroadKeyACL(t *testing.T) {
	cert, key := servingConfig(t)
	api := cert.Controller.ManagementAPI
	if _, err := managementapi.LoadTLSConfig(api.TLSCertificate, api.TLSPrivateKey); err != nil {
		t.Fatalf("private ACL: %v (config %s)", err, key)
	}
	for _, tc := range []struct{ name, ace string }{
		{"public read", "(A;;FR;;;WD)"},
		{"ordinary user write", "(A;;FW;;;BU)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestManagementKeyDACL(t, api.TLSPrivateKey, tc.ace)
			if _, err := managementapi.LoadTLSConfig(api.TLSCertificate, api.TLSPrivateKey); err == nil || err.Error() != "TLS private key must have a Windows ACL limited to the controller account, Local System, and Administrators" {
				t.Fatalf("broad ACL load error = %v", err)
			}
		})
	}
}
