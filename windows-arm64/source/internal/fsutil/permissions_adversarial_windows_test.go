//go:build windows

package fsutil

import (
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func publicPrivacyFixture(t *testing.T, path string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}
func TestWindowsPrivateFileModeBindsHeldDescriptor(t *testing.T) {
	root := t.TempDir()
	original := filepath.Join(root, "original")
	held := filepath.Join(root, "held")
	if err := os.WriteFile(original, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	publicPrivacyFixture(t, original)
	name, err := windows.UTF16PtrFromString(original)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(handle), original)
	defer file.Close()
	if err := os.Rename(original, held); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original, []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	publicPrivacyFixture(t, original)
	before, err := windows.GetNamedSecurityInfo(original, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if err := SetPrivateFileMode(file, 0600); err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(file)
	assertPrivateWindows(t, held)
	after, err := windows.GetNamedSecurityInfo(original, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if before.String() != after.String() {
		t.Fatal("foreign path ACL changed")
	}
	bytes, err := os.ReadFile(original)
	if err != nil || string(bytes) != "foreign" {
		t.Fatalf("foreign bytes=%q err=%v", bytes, err)
	}
}
