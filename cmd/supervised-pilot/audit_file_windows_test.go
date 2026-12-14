package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/winfileacl"
	"golang.org/x/sys/windows"
)

func assertPrivateAuditFile(t *testing.T, path string) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close() // inspection only
	if err := checkWindowsAuditFile(file); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsAuditRefusesBroadExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	const old = "preserve existing data\n"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	setSharedAuditACL(t, path)
	err := appendAuditRecord(path, "0123456789abcdef0123456789abcdef", "started", "server.example", "")
	if !errors.Is(err, winfileacl.ErrUnsafe) {
		t.Fatalf("audit append error = %v, want unsafe ACL refusal", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != old {
		t.Fatalf("existing audit modified: %q, %v", data, err)
	}
}

func setSharedAuditACL(t *testing.T, path string) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		t.Fatal("missing test audit DACL", err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}
