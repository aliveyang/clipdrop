//go:build windows

package transfer

import "os"

// writeMarkOfTheWeb tags received files with NTFS :Zone.Identifier (ZoneId=3)
// so Windows SmartScreen still warns before executing downloaded binaries.
func writeMarkOfTheWeb(destPath string) error {
	return os.WriteFile(destPath+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0o600)
}
