//go:build !windows && !linux && !darwin

package autostart

func IsEnabled() bool         { return false }
func SetEnabled(bool) error   { return nil }
