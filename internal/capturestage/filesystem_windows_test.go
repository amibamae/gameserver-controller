package capturestage

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func sealedCaptureReadOnly(file *os.File, info os.FileInfo) bool {
	return info.Mode().Perm()&0222 == 0 && privateCaptureHandle(file)
}

func markCapturePathPublic(t *testing.T, path string) {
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
		t.Fatal("invalid public ACL test fixture", err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsCaptureRefusesBroadDataACL(t *testing.T) {
	f := newFiles(t)
	ctx := context.Background()
	scope := testScope()
	stream, err := f.Open(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(stream, "abc"); err != nil {
		t.Fatal(err)
	}
	if err := stream.Seal(ctx, testReceipt(scope, "abc"), testOutput()); err != nil {
		t.Fatal(err)
	}
	markCapturePathPublic(t, filepath.Join(stream.(*stage).dir, "data"))
	file, _, err := f.OpenVerified(ctx, scope)
	if file != nil {
		_ = file.Close()
	}
	if file != nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("shared capture path returned file=%t, err=%v", file != nil, err)
	}
}
