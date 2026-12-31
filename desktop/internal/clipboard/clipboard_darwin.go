//go:build darwin && cgo

package clipboard

/*
#cgo darwin LDFLAGS: -framework Cocoa -framework CoreFoundation -framework CoreGraphics
#include <stdlib.h>
#include "clipboard_darwin.h"
*/
import "C"

import (
	"fmt"
	"path/filepath"
	"sync"
	"time"
	"unsafe"
)

type darwinWriter struct {
	opMu      sync.Mutex
	stateMu   sync.Mutex
	locked    bool
	lockFn    func(bool)
	notifyCh  chan bool
	stopCh    chan struct{}
	closeOnce sync.Once
}

func NewPlatformWriter() Writer {
	w := &darwinWriter{
		locked:   C.clipdrop_is_screen_locked() != 0,
		notifyCh: make(chan bool, 4),
		stopCh:   make(chan struct{}),
	}
	go w.dispatchLockCallbacks()
	go w.watchLockState()
	return w
}

func (w *darwinWriter) dispatchLockCallbacks() {
	for {
		select {
		case <-w.stopCh:
			return
		case locked := <-w.notifyCh:
			w.stateMu.Lock()
			fn := w.lockFn
			w.stateMu.Unlock()
			if fn != nil {
				fn(locked)
			}
		}
	}
}

func (w *darwinWriter) refreshLockState() bool {
	cur := C.clipdrop_is_screen_locked() != 0
	w.stateMu.Lock()
	changed := cur != w.locked
	w.locked = cur
	w.stateMu.Unlock()

	if changed {
		select {
		case w.notifyCh <- cur:
		case <-w.stopCh:
		default:
			// Coalesce stale state and deliver the latest transition in order.
			select {
			case <-w.notifyCh:
			default:
			}
			select {
			case w.notifyCh <- cur:
			case <-w.stopCh:
			default:
			}
		}
	}
	return cur
}

func (w *darwinWriter) watchLockState() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-w.stopCh:
			return
		case <-ticker.C:
			w.refreshLockState()
		}
	}
}

func (w *darwinWriter) WriteText(text string) error {
	w.opMu.Lock()
	defer w.opMu.Unlock()

	var cPtr unsafe.Pointer
	if len(text) > 0 {
		cPtr = C.CBytes([]byte(text))
		defer C.free(cPtr)
	}
	if rc := C.clipdrop_pb_write_text((*C.char)(cPtr), C.int(len(text))); rc != 0 {
		return fmt.Errorf("CLIPBOARD_ERROR: NSPasteboard write text failed")
	}
	return nil
}

func (w *darwinWriter) ReadText() (string, error) {
	w.opMu.Lock()
	defer w.opMu.Unlock()

	var outBuf *C.char
	var outLen C.int
	if rc := C.clipdrop_pb_read_text(&outBuf, &outLen); rc != 0 {
		return "", fmt.Errorf("剪贴板中没有文本内容")
	}
	if outBuf == nil || outLen <= 0 {
		if outBuf != nil {
			C.free(unsafe.Pointer(outBuf))
		}
		return "", nil
	}
	defer C.free(unsafe.Pointer(outBuf))
	return C.GoStringN(outBuf, outLen), nil
}

func (w *darwinWriter) WriteFiles(paths []string) error {
	if len(paths) == 0 {
		return nil
	}

	w.opMu.Lock()
	defer w.opMu.Unlock()

	elemSize := unsafe.Sizeof((*C.char)(nil))
	cArray := C.malloc(C.size_t(len(paths)) * C.size_t(elemSize))
	if cArray == nil {
		return fmt.Errorf("CLIPBOARD_ERROR: failed to allocate path array")
	}
	defer C.free(cArray)

	ptrs := unsafe.Slice((**C.char)(cArray), len(paths))
	for i, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		ptrs[i] = C.CString(abs)
	}
	defer func() {
		for _, cs := range ptrs {
			if cs != nil {
				C.free(unsafe.Pointer(cs))
			}
		}
	}()

	if rc := C.clipdrop_pb_write_files((**C.char)(cArray), C.int(len(paths))); rc != 0 {
		return fmt.Errorf("CLIPBOARD_ERROR: NSPasteboard write file URLs failed")
	}
	return nil
}

func (w *darwinWriter) IsLocked() bool {
	return w.refreshLockState()
}

func (w *darwinWriter) SetLockCallback(fn func(locked bool)) {
	w.stateMu.Lock()
	w.lockFn = fn
	w.stateMu.Unlock()
}

func (w *darwinWriter) Close() {
	w.closeOnce.Do(func() {
		close(w.stopCh)
	})
}
