//go:build darwin

package main

import "runtime"

// init pins the main goroutine to OS thread 0 before any AppKit / NSStatusBar
// APIs are invoked, satisfying macOS's strict main-thread requirement.
func init() {
	runtime.LockOSThread()
}
