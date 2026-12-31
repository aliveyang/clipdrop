//go:build windows

package tray

import (
	"context"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	wmUser             = 0x0400
	wmTrayCallback     = wmUser + 1
	wmCommand          = 0x0111
	wmDestroy          = 0x0002
	wmLButtonUp        = 0x0202
	wmLButtonDblClk    = 0x0203
	wmRButtonUp        = 0x0205
	wmContextMenu      = 0x007B
	nimAdd             = 0x00000000
	nimModify          = 0x00000001
	nimDelete          = 0x00000002
	nifMessage         = 0x00000001
	nifIcon            = 0x00000002
	nifTip             = 0x00000004
	nifInfo            = 0x00000010
	niifInfo           = 0x00000001
	mfString           = 0x00000000
	mfChecked          = 0x00000008
	mfSeparator        = 0x00000800
	tpmBottomAlign     = 0x0020
	tpmLeftAlign       = 0x0000
	tpmReturnCmd       = 0x0100
	tpmNonotify        = 0x0080
	pmRemove           = 0x0001
	cmdOpenUI          = 1001
	cmdSendClipboard   = 1002
	cmdOpenDir         = 1003
	cmdToggleDND       = 1004
	cmdToggleAutostart = 1005
	cmdQuit            = 1006
)

var (
	shell32                    = syscall.NewLazyDLL("shell32.dll")
	user32                     = syscall.NewLazyDLL("user32.dll")
	procShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	procRegisterClassExW       = user32.NewProc("RegisterClassExW")
	procCreateWindowExW        = user32.NewProc("CreateWindowExW")
	procDestroyWindow          = user32.NewProc("DestroyWindow")
	procDefWindowProcW         = user32.NewProc("DefWindowProcW")
	procPeekMessageW           = user32.NewProc("PeekMessageW")
	procTranslateMessage       = user32.NewProc("TranslateMessage")
	procDispatchMessageW       = user32.NewProc("DispatchMessageW")
	procCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	procDestroyMenu            = user32.NewProc("DestroyMenu")
	procAppendMenuW            = user32.NewProc("AppendMenuW")
	procTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	procGetCursorPos           = user32.NewProc("GetCursorPos")
	procSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	procPostMessageW           = user32.NewProc("PostMessageW")
	procCreateIconFromResEx    = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon            = user32.NewProc("DestroyIcon")
)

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

type point struct {
	X, Y int32
}

type msgW struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type notifyIconDataW struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UTimeoutOrVer    uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

type trayAction struct {
	kind    string
	status  string
	tooltip string
	title   string
	body    string
}

type winTray struct {
	mu       sync.Mutex
	cb       Callbacks
	actionCh chan trayAction
	stopCh   chan struct{}
	closed   bool
}

var (
	activeWinTrayMu sync.Mutex
	activeWinTray   *winTray
)

func New() Controller {
	return &winTray{
		actionCh: make(chan trayAction, 16),
		stopCh:   make(chan struct{}),
	}
}

func (t *winTray) Start(ctx context.Context, cb Callbacks) error {
	t.mu.Lock()
	t.cb = cb
	t.mu.Unlock()

	activeWinTrayMu.Lock()
	activeWinTray = t
	activeWinTrayMu.Unlock()

	go t.loop(ctx)
	return nil
}

func (t *winTray) RunLoop(ctx context.Context) {
	<-ctx.Done()
}

func (t *winTray) SetStatus(status, tooltip string) {
	select {
	case <-t.stopCh:
	case t.actionCh <- trayAction{kind: "status", status: status, tooltip: tooltip}:
	default:
	}
}

func (t *winTray) Notify(title, body string) {
	select {
	case <-t.stopCh:
	case t.actionCh <- trayAction{kind: "notify", title: title, body: body}:
	default:
	}
}

func (t *winTray) Close() {
	t.mu.Lock()
	if !t.closed {
		t.closed = true
		close(t.stopCh)
	}
	t.mu.Unlock()
}

func createHIcon(status string) uintptr {
	pngData := iconPNGBytes(status)
	if len(pngData) == 0 {
		return 0
	}
	hIcon, _, _ := procCreateIconFromResEx.Call(
		uintptr(unsafe.Pointer(&pngData[0])),
		uintptr(len(pngData)),
		1,          // TRUE = icon
		0x00030000, // version
		32,
		32,
		0,
	)
	return hIcon
}

func copyUTF16Fixed(dst []uint16, s string) {
	u16, err := syscall.UTF16FromString(s)
	if err != nil {
		return
	}
	n := len(u16)
	if n > len(dst) {
		n = len(dst) - 1
	}
	copy(dst, u16[:n])
	if n < len(dst) {
		dst[n] = 0
	} else {
		dst[len(dst)-1] = 0
	}
}

func (t *winTray) showPopupMenu(hwnd uintptr) {
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	appendItem := func(flags uintptr, id uintptr, text string) {
		var ptr uintptr
		if text != "" {
			u, _ := syscall.UTF16PtrFromString(text)
			ptr = uintptr(unsafe.Pointer(u))
		}
		procAppendMenuW.Call(hMenu, flags, id, ptr)
	}

	dndFlags := uintptr(mfString)
	if t.cb.IsDND != nil && t.cb.IsDND() {
		dndFlags |= mfChecked
	}
	autoFlags := uintptr(mfString)
	if t.cb.IsAutostart != nil && t.cb.IsAutostart() {
		autoFlags |= mfChecked
	}

	appendItem(mfString, cmdOpenUI, "打开跨端快投")
	appendItem(mfString, cmdSendClipboard, "发送当前剪贴板")
	appendItem(mfString, cmdOpenDir, "打开接收文件夹")
	appendItem(mfSeparator, 0, "")
	appendItem(dndFlags, cmdToggleDND, "暂停接收（免打扰）")
	appendItem(autoFlags, cmdToggleAutostart, "开机自动启动")
	appendItem(mfSeparator, 0, "")
	appendItem(mfString, cmdQuit, "退出")

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(hwnd)
	cmd, _, _ := procTrackPopupMenu.Call(
		hMenu,
		tpmLeftAlign|tpmBottomAlign|tpmReturnCmd|tpmNonotify,
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		hwnd,
		0,
	)
	procPostMessageW.Call(hwnd, 0, 0, 0)

	switch cmd {
	case cmdOpenUI:
		if t.cb.OnOpenUI != nil {
			go t.cb.OnOpenUI()
		}
	case cmdSendClipboard:
		if t.cb.OnSendClipboard != nil {
			go t.cb.OnSendClipboard()
		}
	case cmdOpenDir:
		if t.cb.OnOpenDir != nil {
			go t.cb.OnOpenDir()
		}
	case cmdToggleDND:
		if t.cb.OnToggleDND != nil {
			go t.cb.OnToggleDND()
		}
	case cmdToggleAutostart:
		if t.cb.OnToggleAuto != nil {
			go t.cb.OnToggleAuto()
		}
	case cmdQuit:
		if t.cb.OnQuit != nil {
			go t.cb.OnQuit()
		}
	}
}

func (t *winTray) loop(ctx context.Context) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	className, _ := syscall.UTF16PtrFromString("ClipDropTrayWindow")
	wndProc := syscall.NewCallback(func(h uintptr, msg uint32, wParam, lParam uintptr) uintptr {
		if msg == wmTrayCallback {
			activeWinTrayMu.Lock()
			inst := activeWinTray
			activeWinTrayMu.Unlock()
			if inst != nil {
				switch lParam {
				case wmLButtonUp, wmLButtonDblClk:
					if inst.cb.OnOpenUI != nil {
						go inst.cb.OnOpenUI()
					}
				case wmRButtonUp, wmContextMenu:
					inst.showPopupMenu(h)
				}
			}
			return 0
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
	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(className)),
		0, 0, 0, 0, 0,
		0, 0, 0, 0,
	)
	if hwnd == 0 {
		return
	}
	defer procDestroyWindow.Call(hwnd)

	curIcon := createHIcon("connecting")
	defer func() {
		if curIcon != 0 {
			procDestroyIcon.Call(curIcon)
		}
	}()

	nid := notifyIconDataW{
		CbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		HWnd:             hwnd,
		UID:              1,
		UFlags:           nifMessage | nifIcon | nifTip,
		UCallbackMessage: wmTrayCallback,
		HIcon:            curIcon,
	}
	copyUTF16Fixed(nid.SzTip[:], "跨端快投 · 正在连接…")
	procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
	defer func() {
		procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	}()

	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.stopCh:
			return
		case act := <-t.actionCh:
			switch act.kind {
			case "status":
				newIcon := createHIcon(act.status)
				oldIcon := curIcon
				if newIcon != 0 {
					curIcon = newIcon
				}
				nid.UFlags = nifIcon | nifTip
				nid.HIcon = curIcon
				copyUTF16Fixed(nid.SzTip[:], act.tooltip)
				procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
				if newIcon != 0 && oldIcon != 0 {
					procDestroyIcon.Call(oldIcon)
				}
			case "notify":
				nid.UFlags = nifInfo
				nid.DwInfoFlags = niifInfo
				copyUTF16Fixed(nid.SzInfoTitle[:], act.title)
				copyUTF16Fixed(nid.SzInfo[:], act.body)
				procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
			}
		case <-ticker.C:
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
