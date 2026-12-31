//go:build darwin && cgo

package tray

/*
#cgo darwin LDFLAGS: -framework Cocoa -framework UserNotifications
#include <stdlib.h>
#include "tray_darwin.h"
*/
import "C"

import (
	"context"
	"os/exec"
	"sync"
	"unsafe"
)

type darwinTray struct {
	mu       sync.Mutex
	cb       Callbacks
	status   string
	tooltip  string
	running  bool
	stopOnce sync.Once
}

var (
	activeDarwinMu   sync.RWMutex
	activeDarwinTray *darwinTray
)

func New() Controller {
	return &darwinTray{
		status:  "connecting",
		tooltip: "跨端快投 · 正在连接…",
	}
}

func (t *darwinTray) Start(ctx context.Context, cb Callbacks) error {
	t.mu.Lock()
	t.cb = cb
	t.mu.Unlock()

	activeDarwinMu.Lock()
	activeDarwinTray = t
	activeDarwinMu.Unlock()
	return nil
}

func (t *darwinTray) RunLoop(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	t.mu.Lock()
	status := t.status
	tooltip := t.tooltip
	t.running = true
	t.mu.Unlock()

	pngBytes := templateIconPNGBytes(status)
	var iconPtr unsafe.Pointer
	if len(pngBytes) > 0 {
		iconPtr = C.CBytes(pngBytes)
		defer C.free(iconPtr)
	}
	cTip := C.CString(tooltip)
	defer C.free(unsafe.Pointer(cTip))

	go func() {
		<-ctx.Done()
		t.stopOnce.Do(func() {
			C.clipdrop_tray_stop()
		})
	}()

	C.clipdrop_tray_run(iconPtr, C.int(len(pngBytes)), boolToCInt(isDisabledStatus(status)), cTip)

	t.mu.Lock()
	t.running = false
	t.mu.Unlock()
}

func (t *darwinTray) SetStatus(status, tooltip string) {
	t.mu.Lock()
	t.status = status
	if tooltip != "" {
		t.tooltip = tooltip
	}
	running := t.running
	curTip := t.tooltip
	t.mu.Unlock()

	if !running {
		return
	}

	pngBytes := templateIconPNGBytes(status)
	var iconPtr unsafe.Pointer
	if len(pngBytes) > 0 {
		iconPtr = C.CBytes(pngBytes)
		defer C.free(iconPtr)
	}
	cTip := C.CString(curTip)
	defer C.free(unsafe.Pointer(cTip))

	C.clipdrop_tray_set_status(iconPtr, C.int(len(pngBytes)), boolToCInt(isDisabledStatus(status)), cTip)
}

func (t *darwinTray) Notify(title, body string) {
	cTitle := C.CString(title)
	cBody := C.CString(body)
	defer C.free(unsafe.Pointer(cTitle))
	defer C.free(unsafe.Pointer(cBody))

	if C.clipdrop_tray_notify(cTitle, cBody) != 0 {
		return
	}

	// Fallback when launched as a bare CLI binary outside ClipDrop.app (no CFBundleIdentifier).
	// Arguments are passed via argv to prevent AppleScript injection.
	if p, err := exec.LookPath("osascript"); err == nil {
		script := "on run argv\ndisplay notification (item 2 of argv) with title (item 1 of argv)\nend run"
		cmd := exec.Command(p, "-e", script, "--", title, body)
		if cmd.Start() == nil {
			go func() { _ = cmd.Wait() }()
		}
	}
}

func (t *darwinTray) Close() {
	t.stopOnce.Do(func() {
		t.mu.Lock()
		running := t.running
		t.mu.Unlock()
		if running {
			C.clipdrop_tray_stop()
		}
	})
	activeDarwinMu.Lock()
	if activeDarwinTray == t {
		activeDarwinTray = nil
	}
	activeDarwinMu.Unlock()
}

func isDisabledStatus(status string) bool {
	return status == "offline" || status == "connecting"
}

func boolToCInt(b bool) C.int {
	if b {
		return 1
	}
	return 0
}

func currentDarwinCallbacks() (Callbacks, bool) {
	activeDarwinMu.RLock()
	inst := activeDarwinTray
	activeDarwinMu.RUnlock()
	if inst == nil {
		return Callbacks{}, false
	}
	inst.mu.Lock()
	cb := inst.cb
	inst.mu.Unlock()
	return cb, true
}

//export goTrayOnOpenUI
func goTrayOnOpenUI() {
	if cb, ok := currentDarwinCallbacks(); ok && cb.OnOpenUI != nil {
		go cb.OnOpenUI()
	}
}

//export goTrayOnSendClipboard
func goTrayOnSendClipboard() {
	if cb, ok := currentDarwinCallbacks(); ok && cb.OnSendClipboard != nil {
		go cb.OnSendClipboard()
	}
}

//export goTrayOnOpenDir
func goTrayOnOpenDir() {
	if cb, ok := currentDarwinCallbacks(); ok && cb.OnOpenDir != nil {
		go cb.OnOpenDir()
	}
}

//export goTrayOnToggleDND
func goTrayOnToggleDND() {
	if cb, ok := currentDarwinCallbacks(); ok && cb.OnToggleDND != nil {
		go cb.OnToggleDND()
	}
}

//export goTrayOnToggleAuto
func goTrayOnToggleAuto() {
	if cb, ok := currentDarwinCallbacks(); ok && cb.OnToggleAuto != nil {
		go cb.OnToggleAuto()
	}
}

//export goTrayOnQuit
func goTrayOnQuit() {
	if cb, ok := currentDarwinCallbacks(); ok && cb.OnQuit != nil {
		go cb.OnQuit()
	}
}

//export goTrayIsDND
func goTrayIsDND() C.int {
	if cb, ok := currentDarwinCallbacks(); ok && cb.IsDND != nil && cb.IsDND() {
		return 1
	}
	return 0
}

//export goTrayIsAutostart
func goTrayIsAutostart() C.int {
	if cb, ok := currentDarwinCallbacks(); ok && cb.IsAutostart != nil && cb.IsAutostart() {
		return 1
	}
	return 0
}
