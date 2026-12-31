//go:build !windows && !darwin

package transfer

func writeMarkOfTheWeb(destPath string) error {
	return nil
}
