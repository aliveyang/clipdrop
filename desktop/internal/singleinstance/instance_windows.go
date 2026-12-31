//go:build windows

package singleinstance

import (
	"syscall"
	"unsafe"
)

var (
	kernel32        = syscall.NewLazyDLL("kernel32.dll")
	procCreateMutex = kernel32.NewProc("CreateMutexW")
	procCloseHandle = kernel32.NewProc("CloseHandle")
)

const errorAlreadyExists = 183

type winLock struct {
	handle uintptr
}

// Acquire returns (lock, true) if this process is the primary instance, or (nil, false) if already running.
func Acquire(name string) (Lock, bool) {
	ptr, err := syscall.UTF16PtrFromString("Local\\" + name)
	if err != nil {
		return &winLock{}, true
	}
	h, _, lastErr := procCreateMutex.Call(0, 0, uintptr(unsafe.Pointer(ptr)))
	if h == 0 {
		return &winLock{}, true
	}
	if errno, ok := lastErr.(syscall.Errno); ok && errno == errorAlreadyExists {
		procCloseHandle.Call(h)
		return nil, false
	}
	return &winLock{handle: h}, true
}

func (w *winLock) SaveWakeURL(wakeURL string) {
	writeStateFile(wakeURL)
}

func (w *winLock) Release() {
	removeStateFile()
	if w.handle != 0 {
		procCloseHandle.Call(w.handle)
		w.handle = 0
	}
}
