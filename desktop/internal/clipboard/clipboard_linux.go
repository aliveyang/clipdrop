//go:build linux

package clipboard

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	clipboardCmdTimeout = 1500 * time.Millisecond
	lockCheckTimeout    = 800 * time.Millisecond
)

type linuxWriter struct{}

func NewPlatformWriter() Writer { return &linuxWriter{} }

// runClipboardCmd executes a clipboard helper with a bounded timeout and closed stdio.
// WaitDelay ensures Wait() cannot hang if a forked background process (e.g. wl-copy) keeps a pipe open.
func runClipboardCmd(timeout time.Duration, input string, path string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.WaitDelay = 500 * time.Millisecond
	cmd.Stdin = strings.NewReader(input)
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("%s timed out after %s", filepath.Base(path), timeout)
		}
		return fmt.Errorf("%s failed: %w", filepath.Base(path), err)
	}
	return nil
}

// WriteText pipes UTF-8 text to wl-copy (Wayland) or xclip/xsel (X11).
// Stdout and Stderr are set to nil so wl-copy's forked background process never hangs Go's Wait().
func (l *linuxWriter) WriteText(text string) error {
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if path, err := exec.LookPath("wl-copy"); err == nil {
			return runClipboardCmd(clipboardCmdTimeout, text, path, "--type", "text/plain;charset=utf-8")
		}
		return fmt.Errorf("CLIPBOARD_ERROR: wl-copy not found on Wayland (install wl-clipboard)")
	}
	if path, err := exec.LookPath("xclip"); err == nil {
		return runClipboardCmd(clipboardCmdTimeout, text, path, "-selection", "clipboard")
	}
	if path, err := exec.LookPath("xsel"); err == nil {
		return runClipboardCmd(clipboardCmdTimeout, text, path, "--clipboard", "--input")
	}
	return fmt.Errorf("CLIPBOARD_ERROR: no clipboard tool found (wl-copy/xclip/xsel)")
}

// runClipboardOutput runs a clipboard read helper with a bounded timeout and WaitDelay.
func runClipboardOutput(timeout time.Duration, path string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.WaitDelay = 500 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("%s timed out after %s", filepath.Base(path), timeout)
		}
		return "", fmt.Errorf("%s failed: %w", filepath.Base(path), err)
	}
	return string(out), nil
}

func (l *linuxWriter) ReadText() (string, error) {
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if path, err := exec.LookPath("wl-paste"); err == nil {
			return runClipboardOutput(clipboardCmdTimeout, path, "--no-newline")
		}
		return "", fmt.Errorf("CLIPBOARD_ERROR: wl-paste not found")
	}
	if path, err := exec.LookPath("xclip"); err == nil {
		return runClipboardOutput(clipboardCmdTimeout, path, "-selection", "clipboard", "-o")
	}
	if path, err := exec.LookPath("xsel"); err == nil {
		return runClipboardOutput(clipboardCmdTimeout, path, "--clipboard", "--output")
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
			return runClipboardCmd(clipboardCmdTimeout, payload, path, "--type", "text/uri-list")
		}
	}
	if path, err := exec.LookPath("xclip"); err == nil {
		return runClipboardCmd(clipboardCmdTimeout, payload, path, "-selection", "clipboard", "-t", "text/uri-list")
	}
	return l.WriteText(paths[0])
}

// parseUserSessionIDs extracts session IDs for the given numeric UID from `loginctl list-sessions --no-legend`.
// Lines have columns: SESSION UID USER SEAT LEADER CLASS TTY IDLE SINCE (varies slightly by systemd version).
func parseUserSessionIDs(listOut, uid string) []string {
	var ids []string
	for _, line := range strings.Split(listOut, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[1] != uid {
			continue
		}
		if len(fields) >= 6 && fields[5] == "manager" {
			continue
		}
		ids = append(ids, fields[0])
	}
	return ids
}

// parseLockedHint parses `loginctl show-session <id> -p LockedHint --value`.
func parseLockedHint(out string) bool {
	return strings.EqualFold(strings.TrimSpace(out), "yes")
}

// isGraphicalSessionLocked parses `loginctl show-session <id> -p Type -p Active -p LockedHint`
// and returns true only for an active Wayland/X11 session with LockedHint=yes.
func isGraphicalSessionLocked(showOut string) bool {
	var sessType, active, locked string
	for _, line := range strings.Split(showOut, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "Type":
			sessType = strings.ToLower(v)
		case "Active":
			active = strings.ToLower(v)
		case "LockedHint":
			locked = strings.ToLower(v)
		}
	}
	return (sessType == "wayland" || sessType == "x11") && active == "yes" && locked == "yes"
}

func (l *linuxWriter) IsLocked() bool {
	loginctlPath, err := exec.LookPath("loginctl")
	if err != nil {
		return false
	}
	if sessID := strings.TrimSpace(os.Getenv("XDG_SESSION_ID")); sessID != "" {
		if out, err := runClipboardOutput(lockCheckTimeout, loginctlPath, "show-session", sessID, "-p", "LockedHint", "--value"); err == nil {
			return parseLockedHint(out)
		}
	}
	listOut, err := runClipboardOutput(lockCheckTimeout, loginctlPath, "list-sessions", "--no-legend")
	if err != nil {
		return false
	}
	for _, sessID := range parseUserSessionIDs(listOut, strconv.Itoa(os.Getuid())) {
		showOut, err := runClipboardOutput(lockCheckTimeout, loginctlPath, "show-session", sessID, "-p", "Type", "-p", "Active", "-p", "LockedHint")
		if err != nil {
			continue
		}
		if isGraphicalSessionLocked(showOut) {
			return true
		}
	}
	return false
}
func (l *linuxWriter) SetLockCallback(func(bool)) {}
func (l *linuxWriter) Close()                     {}
