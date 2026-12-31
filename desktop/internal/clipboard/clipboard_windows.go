//go:build windows

package clipboard

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	cfUnicodeText        = 13
	cfHDrop              = 15
	gmemMoveable         = 0x0002
	wmWTSSessionChange   = 0x02B1
	wtsSessionLock       = 0x7
	wtsSessionUnlock     = 0x8
	notifyForThisSession = 0
	wmDestroy            = 0x0002
	pmRemove             = 0x0001
	hwndMessage          = ^uintptr(2) // HWND_MESSAGE = (HWND)-3
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	wtsapi32 = syscall.NewLazyDLL("wtsapi32.dll")

	procOpenClipboard       = user32.NewProc("OpenClipboard")
	procCloseClipboard      = user32.NewProc("CloseClipboard")
	procEmptyClipboard      = user32.NewProc("EmptyClipboard")
	procSetClipboardData    = user32.NewProc("SetClipboardData")
	procGetClipboardData    = user32.NewProc("GetClipboardData")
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
	procGlobalSize          = kernel32.NewProc("GlobalSize")
	procWTSRegisterSession  = wtsapi32.NewProc("WTSRegisterSessionNotification")
	procWTSUnRegisterSess   = wtsapi32.NewProc("WTSUnRegisterSessionNotification")
)

type clipOpKind int

const (
	opWriteText clipOpKind = iota
	opReadText
	opWriteFiles
)

type clipReq struct {
	kind  clipOpKind
	text  string
	paths []string
	res   chan clipResp
}

type clipResp struct {
	text string
	err  error
}

type dropFiles struct {
	pFiles uint32
	ptX    int32
	ptY    int32
	fNC    uint32
	fWide  uint32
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

var (
	globalLocked   atomic.Bool
	globalLockMu   sync.RWMutex
	globalLockFunc func(bool)
)

type winWriter struct {
	reqCh  chan clipReq
	stopCh chan struct{}
}

// NewPlatformWriter starts a dedicated OS-locked thread for Win32 clipboard operations
// and WTSRegisterSessionNotification (WM_WTSSESSION_CHANGE) lock/unlock tracking.
func NewPlatformWriter() Writer {
	w := &winWriter{
		reqCh:  make(chan clipReq, 16),
		stopCh: make(chan struct{}),
	}
	go w.loop()
	return w
}

func (w *winWriter) doReq(req clipReq) (clipResp, error) {
	select {
	case <-w.stopCh:
		return clipResp{}, errors.New("clipboard writer closed")
	case w.reqCh <- req:
	}
	select {
	case <-w.stopCh:
		return clipResp{}, errors.New("clipboard writer closed")
	case resp := <-req.res:
		return resp, resp.err
	}
}

func (w *winWriter) WriteText(text string) error {
	_, err := w.doReq(clipReq{kind: opWriteText, text: text, res: make(chan clipResp, 1)})
	return err
}

func (w *winWriter) ReadText() (string, error) {
	resp, err := w.doReq(clipReq{kind: opReadText, res: make(chan clipResp, 1)})
	return resp.text, err
}

func (w *winWriter) WriteFiles(paths []string) error {
	_, err := w.doReq(clipReq{kind: opWriteFiles, paths: paths, res: make(chan clipResp, 1)})
	return err
}

func (w *winWriter) IsLocked() bool {
	return globalLocked.Load()
}

func (w *winWriter) SetLockCallback(fn func(locked bool)) {
	globalLockMu.Lock()
	globalLockFunc = fn
	globalLockMu.Unlock()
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
				notifyLockChange(true)
			case wtsSessionUnlock:
				globalLocked.Store(false)
				notifyLockChange(false)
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
			switch req.kind {
			case opWriteText:
				req.res <- clipResp{err: writeUnicodeTextWithRetry(req.text)}
			case opReadText:
				txt, err := readUnicodeTextWithRetry()
				req.res <- clipResp{text: txt, err: err}
			case opWriteFiles:
				req.res <- clipResp{err: writeHDropWithRetry(req.paths)}
			}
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

func notifyLockChange(locked bool) {
	globalLockMu.RLock()
	fn := globalLockFunc
	globalLockMu.RUnlock()
	if fn != nil {
		go fn(locked)
	}
}

func readUnicodeTextWithRetry() (string, error) {
	var lastErr error
	for attempt := 0; attempt < 10; attempt++ {
		r, _, err := procOpenClipboard.Call(0)
		if r == 0 {
			lastErr = err
			time.Sleep(50 * time.Millisecond)
			continue
		}
		hMem, _, getErr := procGetClipboardData.Call(cfUnicodeText)
		if hMem == 0 {
			procCloseClipboard.Call()
			return "", fmt.Errorf("剪贴板中没有文本内容: %w", getErr)
		}
		ptr, _, lockErr := procGlobalLock.Call(hMem)
		if ptr == 0 {
			procCloseClipboard.Call()
			return "", fmt.Errorf("GlobalLock failed: %w", lockErr)
		}
		var u16 []uint16
		const maxChars = 2 * 1024 * 1024
		limit := maxChars
		if sz, _, _ := procGlobalSize.Call(hMem); sz > 0 && int(sz/2) < limit {
			limit = int(sz / 2)
		}
		raw := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), limit)
		u16 = raw
		for i := 0; i < limit; i++ {
			if raw[i] == 0 {
				u16 = raw[:i]
				break
			}
		}
		text := string(utf16.Decode(u16))
		procGlobalUnlock.Call(hMem)
		procCloseClipboard.Call()
		return text, nil
	}
	return "", fmt.Errorf("OpenClipboard contention after retries: %w", lastErr)
}

// writeHDropWithRetry places files on the Windows clipboard via CF_HDROP (DROPFILES)
// so users can press Ctrl+V directly into Explorer, WeChat, Feishu, or browser upload dialogs.
func writeHDropWithRetry(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	var u16 []uint16
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		u16 = append(u16, utf16.Encode([]rune(abs))...)
		u16 = append(u16, 0)
	}
	u16 = append(u16, 0) // double null terminator

	headerSize := unsafe.Sizeof(dropFiles{})
	totalBytes := headerSize + uintptr(len(u16)*2)

	var lastErr error
	for attempt := 0; attempt < 10; attempt++ {
		r, _, err := procOpenClipboard.Call(0)
		if r == 0 {
			lastErr = err
			time.Sleep(50 * time.Millisecond)
			continue
		}
		procEmptyClipboard.Call()
		hMem, _, allocErr := procGlobalAlloc.Call(gmemMoveable, totalBytes)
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
		basePtr := unsafe.Pointer(ptr)
		df := (*dropFiles)(basePtr)
		*df = dropFiles{
			pFiles: uint32(headerSize),
			fWide:  1,
		}
		dst := unsafe.Slice((*uint16)(unsafe.Add(basePtr, headerSize)), len(u16))
		copy(dst, u16)
		procGlobalUnlock.Call(hMem)

		setRet, _, setErr := procSetClipboardData.Call(cfHDrop, hMem)
		if setRet == 0 {
			procGlobalFree.Call(hMem)
			procCloseClipboard.Call()
			return fmt.Errorf("SetClipboardData(CF_HDROP) failed: %w", setErr)
		}
		procCloseClipboard.Call()
		return nil
	}
	return fmt.Errorf("OpenClipboard contention after retries: %w", lastErr)
}
