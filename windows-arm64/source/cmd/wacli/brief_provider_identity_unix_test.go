//go:build !windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/openclaw/wacli/internal/briefops"
)

func fileIdentityForTest(t *testing.T, path string) (int64, int64) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	return int64(stat.Dev), int64(stat.Ino)
}

func TestBriefFileOpenBindsAcceptedDescriptorIdentity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "staged.txt")
	if err := os.WriteFile(path, []byte("same bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	accepted := info.Sys().(*syscall.Stat_t)
	device, inode := int64(accepted.Dev), int64(accepted.Ino)
	hash := sha256.Sum256([]byte("same bytes"))
	file := briefops.File{Path: path, SHA256: hex.EncodeToString(hash[:]), Size: 10, Name: "staged.txt", MIME: "text/plain", Presentation: "document", ExpectedDevice: &device, ExpectedInode: &inode}
	if _, err := readBriefFile(file); err != nil {
		t.Fatalf("accepted descriptor rejected: %v", err)
	}
	foreign := filepath.Join(dir, "foreign.txt")
	if err := os.WriteFile(foreign, []byte("same bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(foreign, path); err != nil {
		t.Fatal(err)
	}
	if _, err := readBriefFile(file); err == nil {
		t.Fatal("same-byte foreign inode accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "another.txt"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := readBriefFile(file); err == nil {
		t.Fatal("symlink accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("wrong byte"), 0600); err != nil {
		t.Fatal(err)
	}
	changed, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	changedStat := changed.Sys().(*syscall.Stat_t)
	newDevice, newInode := int64(changedStat.Dev), int64(changedStat.Ino)
	file.ExpectedDevice, file.ExpectedInode = &newDevice, &newInode
	if _, err := readBriefFile(file); err == nil {
		t.Fatal("changed digest accepted")
	}
}

func createBriefEraseLink(target, link string) error { return os.Symlink(target, link) }
