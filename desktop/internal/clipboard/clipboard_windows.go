//go:build windows

package clipboard

import (
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	cfUnicodeText          = 13
	gmemMoveable           = 0x0002
	wmWTSSessionChange     = 0x02B1
	wtsSessionLock         = 0x7
	wtsSessionUnlock       = 0x8
	notifyForThisSession   = 0
	wmDestroy              = 0x0002
	pmRemove               = 0x0001
	hwndMessage            = ^uintptr(2) // HWND_MESSAGE = (HWND)-3
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	wtsapi32 = syscall.NewLazyDLL("wtsapi32.dll")

	procOpenClipboard       = user32.NewProc("OpenClipboard")
	procCloseClipboard      = user32.NewProc("CloseClipboard")
	procEmptyClipboard      = user32.NewProc("EmptyClipboard")
	procSetClipboardData    = user32.NewProc("SetClipboardData")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDestroyWindow       = user32.NewProc("DestroyWindow")
	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procPeekMessageW        = user32.NewProc("PeekMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procGlobalAlloc         = kernel32.NewProc("GlobalAlloc")
	procGlobalLock          = kernel32.NewProc("GlobalLock")
	procGlobalUnlock        = kernel32.NewProc("GlobalUnlock")
	procGlobalFree          = kernel32.NewProc("GlobalFree")
	procWTSRegisterSession  = wtsapi32.NewProc("WTSRegisterSessionNotification")
	procWTSUnRegisterSess   = wtsapi32.NewProc("WTSUnRegisterSessionNotification")
)

type writeReq struct {
	text string
	err  chan error
}

type wndClassExW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type msgW struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

var globalLocked atomic.Bool

type winWriter struct {
	reqCh  chan writeReq
	stopCh chan struct{}
}

// NewPlatformWriter starts a dedicated OS-locked thread for Win32 clipboard writes
// and WTSRegisterSessionNotification (WM_WTSSESSION_CHANGE) lock/unlock tracking.
// NOTE: Phase 2 will also register custom format "PNG" alongside CF_DIB for bitmap images.
func NewPlatformWriter() Writer {
	w := &winWriter{
		reqCh:  make(chan writeReq, 16),
		stopCh: make(chan struct{}),
	}
	go w.loop()
	return w
}

func (w *winWriter) WriteText(text string) error {
	ch := make(chan error, 1)
	w.reqCh <- writeReq{text: text, err: ch}
	return <-ch
}

func (w *winWriter) IsLocked() bool {
	return globalLocked.Load()
}

func (w *winWriter) Close() {
	select {
	case <-w.stopCh:
	default:
		close(w.stopCh)
	}
}

func (w *winWriter) loop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Hidden message-only window for real Windows session lock/unlock events
	var hwnd uintptr
	className, _ := syscall.UTF16PtrFromString("ClipDropWTSWatcher")
	wndProc := syscall.NewCallback(func(h uintptr, msg uint32, wParam, lParam uintptr) uintptr {
		if msg == wmWTSSessionChange {
			switch wParam {
			case wtsSessionLock:
				globalLocked.Store(true)
			case wtsSessionUnlock:
				globalLocked.Store(false)
			}
		}
		if msg == wmDestroy {
			return 0
		}
		ret, _, _ := procDefWindowProcW.Call(h, uintptr(msg), wParam, lParam)
		return ret
	})
	wc := wndClassExW{
		Size:      uint32(unsafe.Sizeof(wndClassExW{})),
		WndProc:   wndProc,
		ClassName: className,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	hwnd, _, _ = procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(className)),
		0, 0, 0, 0, 0,
		hwndMessage, 0, 0, 0,
	)
	if hwnd != 0 {
		procWTSRegisterSession.Call(hwnd, notifyForThisSession)
		defer func() {
			procWTSUnRegisterSess.Call(hwnd)
			procDestroyWindow.Call(hwnd)
		}()
	}

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-w.stopCh:
			return
		case req := <-w.reqCh:
			req.err <- writeUnicodeTextWithRetry(req.text)
		case <-ticker.C:
			if hwnd != 0 {
				var m msgW
				for {
					r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), hwnd, 0, 0, pmRemove)
					if r == 0 {
						break
					}
					procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
					procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
				}
			}
		}
	}
}

func writeUnicodeTextWithRetry(text string) error {
	// Normalize LF -> CRLF without doubling existing CRLF, and append UTF-16 null terminator.
	normalized := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
	u16 := utf16.Encode([]rune(normalized))
	u16 = append(u16, 0) // trailing UTF-16LE \x00\x00
	byteLen := uintptr(len(u16) * 2)

	var lastErr error
	for attempt := 0; attempt < 10; attempt++ {
		r, _, err := procOpenClipboard.Call(0)
		if r == 0 {
			lastErr = err
			time.Sleep(50 * time.Millisecond)
			continue
		}
		procEmptyClipboard.Call()
		hMem, _, allocErr := procGlobalAlloc.Call(gmemMoveable, byteLen)
		if hMem == 0 {
			procCloseClipboard.Call()
			return fmt.Errorf("GlobalAlloc failed: %w", allocErr)
		}
		ptr, _, lockErr := procGlobalLock.Call(hMem)
		if ptr == 0 {
			procGlobalFree.Call(hMem)
			procCloseClipboard.Call()
			return fmt.Errorf("GlobalLock failed: %w", lockErr)
		}
		dst := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), len(u16))
		copy(dst, u16)
		procGlobalUnlock.Call(hMem)

		setRet, _, setErr := procSetClipboardData.Call(cfUnicodeText, hMem)
		if setRet == 0 {
			// Only free hMem on failure; on success Windows owns the allocation!
			procGlobalFree.Call(hMem)
			procCloseClipboard.Call()
			return fmt.Errorf("SetClipboardData failed: %w", setErr)
		}
		procCloseClipboard.Call()
		return nil
	}
	return fmt.Errorf("OpenClipboard contention after retries: %w", lastErr)
}
