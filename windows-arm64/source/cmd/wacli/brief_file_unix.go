//go:build !windows

package main

import (
	"os"
	"syscall"

	"github.com/openclaw/wacli/internal/briefops"
	"golang.org/x/sys/unix"
)

func briefFileIdentityMatches(_ *os.File, opened os.FileInfo, file briefops.File) bool {
	if file.ExpectedDevice == nil || file.ExpectedInode == nil || *file.ExpectedDevice < 0 || *file.ExpectedInode <= 0 {
		return false
	}
	stat, ok := opened.Sys().(*syscall.Stat_t)
	return ok && uint64(stat.Dev) == uint64(*file.ExpectedDevice) && uint64(stat.Ino) == uint64(*file.ExpectedInode)
}

// O_NOFOLLOW applies at the actual open, closing the Lstat/open swap window.
func openBriefFileNoFollow(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}
