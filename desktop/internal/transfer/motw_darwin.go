//go:build darwin

package transfer

import (
	"time"

	"golang.org/x/sys/unix"
)

// writeMarkOfTheWeb tags received files with the macOS com.apple.quarantine xattr
// without following symlinks, so Gatekeeper still warns before opening downloads.
func writeMarkOfTheWeb(destPath string) error {
	val := formatMacQuarantineValue(time.Now())
	return unix.Lsetxattr(destPath, "com.apple.quarantine", []byte(val), 0)
}
