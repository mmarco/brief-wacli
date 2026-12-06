//go:build windows

package store

import "testing"

// Windows privacy is asserted through the actual DACL, not an unsupported umask.
func setDBTestUmask(t *testing.T) { t.Helper() }
