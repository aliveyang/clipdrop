//go:build darwin

package autostart

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

const darwinLaunchctlTimeout = 3 * time.Second

func runLaunchctl(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), darwinLaunchctlTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "launchctl", args...)
	cmd.WaitDelay = 500 * time.Millisecond
	return cmd.Output()
}

func launchAgentPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", darwinLaunchAgentLabel+".plist"), nil
}

func IsEnabled() bool {
	p, err := launchAgentPath()
	if err != nil {
		return false
	}
	if _, err := os.Stat(p); err != nil {
		return false
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	if out, err := runLaunchctl("print-disabled", domain); err == nil {
		if isLaunchAgentDisabledInPrintOutput(string(out), darwinLaunchAgentLabel) {
			return false
		}
	}
	return true
}

func SetEnabled(enable bool) error {
	p, err := launchAgentPath()
	if err != nil {
		return err
	}
	domainTarget := fmt.Sprintf("gui/%d/%s", os.Getuid(), darwinLaunchAgentLabel)

	if !enable {
		err := os.Remove(p)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		// Disable future login launches without calling `launchctl bootout`,
		// which would immediately SIGTERM the currently running instance if launched by launchd.
		_, _ = runLaunchctl("disable", domainTarget)
		return nil
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}
	if err := validateDarwinAutostartPath(exe); err != nil {
		return err
	}
	data, err := buildLaunchAgentPlist(darwinLaunchAgentLabel, exe)
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Atomic write so launchd never observes a partially written plist.
	tmpFile, err := os.CreateTemp(dir, ".clipdrop-launchagent-*.plist.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmpFile.Chmod(0o644); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, p); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	// Clear any prior disabled override without immediately spawning a second instance.
	_, _ = runLaunchctl("enable", domainTarget)
	return nil
}
