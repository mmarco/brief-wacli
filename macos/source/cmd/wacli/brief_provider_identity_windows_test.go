//go:build windows

package main

import "os"

func fileIdentityForTest(_ os.FileInfo) (int64, int64) { return 0, 0 }
