//go:build windows

package main

import (
	"fmt"
	"os"

	"github.com/openclaw/wacli/internal/briefops"
)

func briefFileIdentityMatches(_ os.FileInfo, _ briefops.File) bool { return false }

// File dispatch fails closed until a no-follow handle implementation is
// available on Windows; text and groups retain their supported seams.
func openBriefFileNoFollow(_ string) (*os.File, error) {
	return nil, fmt.Errorf("no-follow staged file open unavailable")
}
