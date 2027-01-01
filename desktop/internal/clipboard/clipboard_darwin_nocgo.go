//go:build darwin && !cgo

package clipboard

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const darwinClipboardTimeout = 2 * time.Second

type darwinNoCGOWriter struct{}

func NewPlatformWriter() Writer { return &darwinNoCGOWriter{} }

func utf8Env() []string {
	env := os.Environ()
	return append(env, "LANG=en_US.UTF-8", "LC_CTYPE=UTF-8")
}

func (d *darwinNoCGOWriter) WriteText(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), darwinClipboardTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pbcopy")
	cmd.WaitDelay = 500 * time.Millisecond
	cmd.Env = utf8Env()
	cmd.Stdin = strings.NewReader(text)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pbcopy failed: %w", err)
	}
	return nil
}

func (d *darwinNoCGOWriter) ReadText() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), darwinClipboardTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pbpaste")
	cmd.WaitDelay = 500 * time.Millisecond
	cmd.Env = utf8Env()
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("pbpaste failed: %w", err)
	}
	return string(out), nil
}

func (d *darwinNoCGOWriter) WriteFiles(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	abs, err := filepath.Abs(paths[0])
	if err != nil {
		abs = paths[0]
	}
	if p, err := exec.LookPath("osascript"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), darwinClipboardTimeout)
		defer cancel()
		script := "on run argv\nset the clipboard to POSIX file (item 1 of argv)\nend run"
		cmd := exec.CommandContext(ctx, p, "-e", script, "--", abs)
		cmd.WaitDelay = 500 * time.Millisecond
		cmd.Env = utf8Env()
		if err := cmd.Run(); err == nil {
			return nil
		}
	}
	return d.WriteText(abs)
}

func (d *darwinNoCGOWriter) IsLocked() bool             { return false }
func (d *darwinNoCGOWriter) SetLockCallback(func(bool)) {}
func (d *darwinNoCGOWriter) Close()                     {}
