//go:build darwin

package singleinstance

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

type darwinLock struct {
	file       *os.File
	savedState bool
}

func Acquire(name string) (Lock, bool) {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir = os.TempDir()
	} else {
		dir = filepath.Join(dir, "clipdrop")
		_ = os.MkdirAll(dir, 0o700)
	}
	lockPath := filepath.Join(dir, fmt.Sprintf("%s-%d.lock", name, os.Getuid()))
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return &darwinLock{}, true
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, false
	}
	return &darwinLock{file: f}, true
}

func (l *darwinLock) SaveWakeURL(wakeURL string) {
	if l.file != nil {
		writeStateFile(wakeURL)
		l.savedState = true
	}
}

func (l *darwinLock) Release() {
	if l.savedState {
		removeStateFile()
		l.savedState = false
	}
	if l.file != nil {
		_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
		_ = l.file.Close()
		l.file = nil
	}
}
