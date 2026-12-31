//go:build darwin && !cgo

package clipboard

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type darwinNoCGOWriter struct{}

func NewPlatformWriter() Writer { return &darwinNoCGOWriter{} }

func utf8Env() []string {
	env := os.Environ()
	return append(env, "LANG=en_US.UTF-8", "LC_CTYPE=UTF-8")
}

func (d *darwinNoCGOWriter) WriteText(text string) error {
	cmd := exec.Command("pbcopy")
	cmd.Env = utf8Env()
	cmd.Stdin = strings.NewReader(text)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pbcopy failed: %w", err)
	}
	return nil
}

func (d *darwinNoCGOWriter) ReadText() (string, error) {
	cmd := exec.Command("pbpaste")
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
		script := "on run argv\nset the clipboard to POSIX file (item 1 of argv)\nend run"
		cmd := exec.Command(p, "-e", script, "--", abs)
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
