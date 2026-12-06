//go:build !windows

package store

import (
	"syscall"
	"testing"
)

func setDBTestUmask(t *testing.T) {
	t.Helper()
	old := syscall.Umask(0022)
	t.Cleanup(func() { syscall.Umask(old) })
}
