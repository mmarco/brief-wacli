//go:build windows

package briefops

// FileIdentityNumber preserves the complete nonnegative native file-ID wire range.
type FileIdentityNumber = uint64

func validFileIdentityNumbers(device, inode FileIdentityNumber) bool {
	return inode > 0
}
