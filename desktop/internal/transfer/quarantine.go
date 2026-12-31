package transfer

import (
	"fmt"
	"time"
)

// formatMacQuarantineValue produces the macOS com.apple.quarantine extended attribute payload
// (equivalent to Windows NTFS :Zone.Identifier) so Gatekeeper still inspects received downloads.
func formatMacQuarantineValue(now time.Time) string {
	ts := now.Unix()
	if ts < 0 {
		ts = 0
	}
	return fmt.Sprintf("0081;%08x;ClipDrop;", ts)
}
