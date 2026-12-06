//go:build !windows

package briefops

// Preserve the existing signed, JavaScript-safe acceptance contract on Mac and Unix.
type FileIdentityNumber = int64

func validFileIdentityNumbers(device, inode FileIdentityNumber) bool {
	const maxSafeInteger = int64(1<<53 - 1)
	return device >= 0 && device <= maxSafeInteger && inode > 0 && inode <= maxSafeInteger
}
