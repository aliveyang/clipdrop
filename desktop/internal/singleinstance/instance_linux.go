//go:build linux

package singleinstance

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

type linuxLock struct {
	file *os.File
}

func Acquire(name string) (Lock, bool) {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	lockPath := filepath.Join(dir, fmt.Sprintf("%s-%d.lock", name, os.Getuid()))
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return &linuxLock{}, true
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, false
	}
	return &linuxLock{file: f}, true
}

func (l *linuxLock) SaveWakeURL(wakeURL string) {
	writeStateFile(wakeURL)
}

func (l *linuxLock) Release() {
	removeStateFile()
	if l.file != nil {
		_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
		_ = l.file.Close()
		l.file = nil
	}
}
