//go:build !windows

package fsutil

import "os"

func SetPrivateMode(path string, mode os.FileMode) error       { return os.Chmod(path, mode) }
func SetPrivateFileMode(file *os.File, mode os.FileMode) error { return file.Chmod(mode) }
