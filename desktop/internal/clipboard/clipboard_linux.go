//go:build linux

package clipboard

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

type linuxWriter struct{}

func NewPlatformWriter() Writer { return &linuxWriter{} }

// WriteText pipes UTF-8 text to wl-copy (Wayland) or xclip/xsel (X11).
// Stdout and Stderr are set to nil so wl-copy's forked background process never hangs Go's Wait().
func (l *linuxWriter) WriteText(text string) error {
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if path, err := exec.LookPath("wl-copy"); err == nil {
			cmd := exec.Command(path, "--type", "text/plain;charset=utf-8")
			cmd.Stdin = strings.NewReader(text)
			cmd.Stdout = nil
			cmd.Stderr = nil
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("wl-copy failed: %w", err)
			}
			return nil
		}
		return fmt.Errorf("CLIPBOARD_ERROR: wl-copy not found on Wayland (install wl-clipboard)")
	}
	if path, err := exec.LookPath("xclip"); err == nil {
		cmd := exec.Command(path, "-selection", "clipboard")
		cmd.Stdin = strings.NewReader(text)
		cmd.Stdout = nil
		cmd.Stderr = nil
		return cmd.Run()
	}
	if path, err := exec.LookPath("xsel"); err == nil {
		cmd := exec.Command(path, "--clipboard", "--input")
		cmd.Stdin = strings.NewReader(text)
		cmd.Stdout = nil
		cmd.Stderr = nil
		return cmd.Run()
	}
	return fmt.Errorf("CLIPBOARD_ERROR: no clipboard tool found (wl-copy/xclip/xsel)")
}

func (l *linuxWriter) IsLocked() bool { return false }
func (l *linuxWriter) Close()         {}
