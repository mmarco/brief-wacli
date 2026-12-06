//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"

	"github.com/openclaw/wacli/internal/briefops"
	"golang.org/x/sys/windows"
	"testing"
)

func fileIdentityForTest(t *testing.T, path string) (briefops.FileIdentityNumber, briefops.FileIdentityNumber) {
	t.Helper()
	file, err := openBriefFileNoFollow(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	facts, err := briefWindowsFacts(windows.Handle(file.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	return facts.device, facts.inode
}

func createBriefEraseLink(target, link string) error {
	return exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", "mklink", "/J", link, filepath.Dir(target)).Run()
}
