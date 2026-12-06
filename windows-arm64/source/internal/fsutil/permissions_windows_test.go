//go:build windows

package fsutil

import (
	"github.com/openclaw/wacli/internal/testdata/testsupport"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"testing"
)

func assertPrivateWindows(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	testsupport.AssertPrivateMode(t, path, info, 0600)
}
func TestWindowsPrivateDirectories(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "create", true: "repair"}[existing], func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "private")
			if existing {
				if err := os.Mkdir(dir, 0755); err != nil {
					t.Fatal(err)
				}
			}
			if err := EnsurePrivateDir(dir); err != nil {
				t.Fatal(err)
			}
			assertPrivateWindows(t, dir)
		})
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := EnsurePrivateDir(file); err == nil {
		t.Fatal("file accepted as directory")
	}
}
func TestWindowsPrivateWrites(t *testing.T) {
	for _, atomic := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "atomic"}[atomic], func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, "file")
			write := WritePrivateFile
			if atomic {
				write = WritePrivateFileAtomic
			}
			for _, value := range []string{"old-secret", "new-secret"} {
				if _, err := os.Stat(file); err == nil {
					publicPrivacyFixture(t, file)
				}
				if err := write(file, []byte(value)); err != nil {
					t.Fatal(err)
				}
				assertPrivateWindows(t, file)
				bytes, err := os.ReadFile(file)
				if err != nil || string(bytes) != value {
					t.Fatalf("bytes=%q err=%v", bytes, err)
				}
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 1 {
				t.Fatalf("temp files leaked: %v %v", entries, err)
			}
		})
	}
}
func TestWindowsWritableDirectoryRetainsExistingACL(t *testing.T) {
	dir := t.TempDir()
	publicPrivacyFixture(t, dir)
	before, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureWritableDir(dir); err != nil {
		t.Fatal(err)
	}
	after, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if before.String() != after.String() {
		t.Fatal("existing directory ACL changed")
	}
	created := filepath.Join(dir, "new")
	if err := EnsureWritableDir(created); err != nil {
		t.Fatal(err)
	}
	assertPrivateWindows(t, created)
}
func TestWindowsWritableDirectoryRefusesDeniedCreate(t *testing.T) {
	dir := t.TempDir()
	original, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	oldACL, _, err := original.DACL()
	if err != nil {
		t.Fatal(err)
	}
	token, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(D;;0x2;;;" + token.User.Sid.String() + ")(A;;FA;;;" + token.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.UNPROTECTED_DACL_SECURITY_INFORMATION, nil, nil, oldACL, nil); err != nil {
			t.Error(err)
		}
	})
	if err := EnsureWritableDir(dir); err == nil {
		t.Fatal("write-denied directory accepted")
	}
}
