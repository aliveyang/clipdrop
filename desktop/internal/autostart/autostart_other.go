//go:build !windows && !linux

package autostart

func IsEnabled() bool         { return false }
func SetEnabled(bool) error   { return nil }
