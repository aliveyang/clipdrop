//go:build linux

package clipboard

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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

func (l *linuxWriter) ReadText() (string, error) {
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if path, err := exec.LookPath("wl-paste"); err == nil {
			out, err := exec.Command(path, "--no-newline").Output()
			if err != nil {
				return "", fmt.Errorf("wl-paste failed: %w", err)
			}
			return string(out), nil
		}
		return "", fmt.Errorf("CLIPBOARD_ERROR: wl-paste not found")
	}
	if path, err := exec.LookPath("xclip"); err == nil {
		out, err := exec.Command(path, "-selection", "clipboard", "-o").Output()
		if err != nil {
			return "", fmt.Errorf("xclip read failed: %w", err)
		}
		return string(out), nil
	}
	if path, err := exec.LookPath("xsel"); err == nil {
		out, err := exec.Command(path, "--clipboard", "--output").Output()
		if err != nil {
			return "", fmt.Errorf("xsel read failed: %w", err)
		}
		return string(out), nil
	}
	return "", fmt.Errorf("CLIPBOARD_ERROR: no clipboard reader found (wl-paste/xclip/xsel)")
}

// WriteFiles writes a text/uri-list payload so Linux file managers and chat apps paste the actual file.
func (l *linuxWriter) WriteFiles(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	var b strings.Builder
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		u := url.URL{Scheme: "file", Path: abs}
		b.WriteString(u.String())
		b.WriteString("\r\n")
	}
	payload := b.String()
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if path, err := exec.LookPath("wl-copy"); err == nil {
			cmd := exec.Command(path, "--type", "text/uri-list")
			cmd.Stdin = strings.NewReader(payload)
			cmd.Stdout = nil
			cmd.Stderr = nil
			return cmd.Run()
		}
	}
	if path, err := exec.LookPath("xclip"); err == nil {
		cmd := exec.Command(path, "-selection", "clipboard", "-t", "text/uri-list")
		cmd.Stdin = strings.NewReader(payload)
		cmd.Stdout = nil
		cmd.Stderr = nil
		return cmd.Run()
	}
	return l.WriteText(paths[0])
}

func (l *linuxWriter) IsLocked() bool             { return false }
func (l *linuxWriter) SetLockCallback(func(bool)) {}
func (l *linuxWriter) Close()                     {}
