package fsutil

import (
	"fmt"
	"os"
	"runtime"
)

func EnsurePrivateDir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create dir: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat dir: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	if err := SetPrivateMode(path, 0o700); err != nil {
		return fmt.Errorf("chmod dir: %w", err)
	}
	return nil
}

func EnsureWritableDir(path string) error {
	var initialErr error
	if runtime.GOOS == "windows" {
		_, initialErr = os.Stat(path)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create dir: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat dir: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	if os.IsNotExist(initialErr) {
		if err := SetPrivateMode(path, 0700); err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(path, ".wacli-write-test-*")
	if err != nil {
		return fmt.Errorf("write test dir: %w", err)
	}
	name := f.Name()
	closeErr := f.Close()
	removeErr := os.Remove(name)
	if closeErr != nil {
		return fmt.Errorf("close write test file: %w", closeErr)
	}
	if removeErr != nil {
		return fmt.Errorf("remove write test file: %w", removeErr)
	}
	return nil
}
