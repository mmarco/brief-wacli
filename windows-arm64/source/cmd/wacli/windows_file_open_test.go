//go:build windows

package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWindowsBriefOpenHoldsVerifiedBytes(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "original.txt")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := openBriefFileNoFollow(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := os.Rename(path, path+".held"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replaced"), 0600); err != nil {
		t.Fatal(err)
	}
	bytes, err := io.ReadAll(file)
	if err != nil || string(bytes) != "original" {
		t.Fatalf("held descriptor: %q %v", bytes, err)
	}
}

func TestWindowsBriefOpenRefusesPathAliasesAndJunctions(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	path := filepath.Join(root, "original.txt")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+":stream", []byte("stream"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	for _, candidate := range []string{filepath.VolumeName(root) + "original.txt", path + ":stream", "\\\\server\\share\\file.txt", "\\\\?\\" + path, "\\\\.\\" + path} {
		if file, err := openBriefFileNoFollow(candidate); err == nil {
			file.Close()
			t.Fatalf("unsafe path accepted: %s", candidate)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "foreign.txt"), []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	junction := filepath.Join(root, "linked")
	cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", "mklink", "/J", junction, outside)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("native junction: %s %v", out, err)
	}
	if file, err := openBriefFileNoFollow(filepath.Join(junction, "foreign.txt")); err == nil {
		file.Close()
		t.Fatal("junction traversal accepted")
	}
	if bytes, err := os.ReadFile(filepath.Join(outside, "foreign.txt")); err != nil || string(bytes) != "foreign" {
		t.Fatalf("foreign bytes changed: %q %v", bytes, err)
	}
}
