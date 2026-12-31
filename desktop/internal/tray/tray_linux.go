//go:build linux

package tray

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
)

const (
	sniPath      = dbus.ObjectPath("/StatusNotifierItem")
	menuPath     = dbus.ObjectPath("/MenuBar")
	sniInterface = "org.kde.StatusNotifierItem"
	menuIface    = "com.canonical.dbusmenu"
)

type iconPixmap struct {
	Width  int32
	Height int32
	Data   []byte
}

type tooltipStruct struct {
	IconName string
	Pixmaps  []iconPixmap
	Title    string
	Body     string
}

type menuLayoutItem struct {
	ID       int32
	Props    map[string]dbus.Variant
	Children []dbus.Variant
}

type linuxTray struct {
	mu      sync.Mutex
	conn    *dbus.Conn
	props   *prop.Properties
	cb      Callbacks
	tooltip string
	status  string
	rev     uint32
}

func New() Controller {
	return &linuxTray{
		tooltip: "跨端快投 · 正在连接…",
		status:  "connecting",
		rev:     1,
	}
}

type sniObject struct {
	t *linuxTray
}

func (s *sniObject) Activate(x, y int32) *dbus.Error {
	if s.t.cb.OnOpenUI != nil {
		go s.t.cb.OnOpenUI()
	}
	return nil
}

func (s *sniObject) SecondaryActivate(x, y int32) *dbus.Error {
	return s.Activate(x, y)
}

func (s *sniObject) ContextMenu(x, y int32) *dbus.Error {
	return s.Activate(x, y)
}

func (s *sniObject) Scroll(delta int32, orientation string) *dbus.Error {
	return nil
}

type menuObject struct {
	t *linuxTray
}

func (m *menuObject) buildLayout() menuLayoutItem {
	dndState := int32(0)
	if m.t.cb.IsDND != nil && m.t.cb.IsDND() {
		dndState = 1
	}
	autoState := int32(0)
	if m.t.cb.IsAutostart != nil && m.t.cb.IsAutostart() {
		autoState = 1
	}
	mkItem := func(id int32, label string) dbus.Variant {
		return dbus.MakeVariant(menuLayoutItem{
			ID: id,
			Props: map[string]dbus.Variant{
				"label":   dbus.MakeVariant(label),
				"enabled": dbus.MakeVariant(true),
				"visible": dbus.MakeVariant(true),
			},
		})
	}
	mkCheck := func(id int32, label string, state int32) dbus.Variant {
		return dbus.MakeVariant(menuLayoutItem{
			ID: id,
			Props: map[string]dbus.Variant{
				"label":        dbus.MakeVariant(label),
				"toggle-type":  dbus.MakeVariant("checkmark"),
				"toggle-state": dbus.MakeVariant(state),
				"enabled":      dbus.MakeVariant(true),
				"visible":      dbus.MakeVariant(true),
			},
		})
	}
	mkSep := func(id int32) dbus.Variant {
		return dbus.MakeVariant(menuLayoutItem{
			ID: id,
			Props: map[string]dbus.Variant{
				"type":    dbus.MakeVariant("separator"),
				"visible": dbus.MakeVariant(true),
			},
		})
	}
	return menuLayoutItem{
		ID: 0,
		Props: map[string]dbus.Variant{
			"children-display": dbus.MakeVariant("submenu"),
		},
		Children: []dbus.Variant{
			mkItem(1, "打开跨端快投"),
			mkItem(2, "发送当前剪贴板"),
			mkItem(3, "打开接收文件夹"),
			mkSep(4),
			mkCheck(5, "暂停接收（免打扰）", dndState),
			mkCheck(6, "开机自动启动", autoState),
			mkSep(7),
			mkItem(8, "退出"),
		},
	}
}

func (m *menuObject) GetLayout(parentID int32, recursionDepth int32, propertyNames []string) (uint32, menuLayoutItem, *dbus.Error) {
	m.t.mu.Lock()
	rev := m.t.rev
	m.t.mu.Unlock()
	return rev, m.buildLayout(), nil
}

func (m *menuObject) GetGroupProperties(ids []int32, propertyNames []string) ([]struct {
	ID    int32
	Props map[string]dbus.Variant
}, *dbus.Error) {
	return nil, nil
}

func (m *menuObject) GetProperty(id int32, name string) (dbus.Variant, *dbus.Error) {
	return dbus.MakeVariant(""), nil
}

func (m *menuObject) Event(id int32, eventID string, data dbus.Variant, timestamp uint32) *dbus.Error {
	if eventID != "clicked" {
		return nil
	}
	switch id {
	case 1:
		if m.t.cb.OnOpenUI != nil {
			go m.t.cb.OnOpenUI()
		}
	case 2:
		if m.t.cb.OnSendClipboard != nil {
			go m.t.cb.OnSendClipboard()
		}
	case 3:
		if m.t.cb.OnOpenDir != nil {
			go m.t.cb.OnOpenDir()
		}
	case 5:
		if m.t.cb.OnToggleDND != nil {
			go func() {
				m.t.cb.OnToggleDND()
				m.t.bumpMenu()
			}()
		}
	case 6:
		if m.t.cb.OnToggleAuto != nil {
			go func() {
				m.t.cb.OnToggleAuto()
				m.t.bumpMenu()
			}()
		}
	case 8:
		if m.t.cb.OnQuit != nil {
			go m.t.cb.OnQuit()
		}
	}
	return nil
}

func (m *menuObject) AboutToShow(id int32) (bool, *dbus.Error) {
	return true, nil
}

func (t *linuxTray) bumpMenu() {
	t.mu.Lock()
	t.rev++
	rev := t.rev
	conn := t.conn
	t.mu.Unlock()
	if conn != nil {
		_ = conn.Emit(menuPath, menuIface+".LayoutUpdated", rev, int32(0))
	}
}

func (t *linuxTray) Start(ctx context.Context, cb Callbacks) error {
	t.mu.Lock()
	t.cb = cb
	t.mu.Unlock()

	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return err
	}

	busName := fmt.Sprintf("org.kde.StatusNotifierItem-%d-1", os.Getpid())
	reply, err := conn.RequestName(busName, dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		_ = conn.Close()
		return fmt.Errorf("request dbus name failed")
	}

	t.mu.Lock()
	t.conn = conn
	tooltipBody := t.tooltip
	t.mu.Unlock()

	go func() {
		<-ctx.Done()
		t.Close()
	}()

	sni := &sniObject{t: t}
	menu := &menuObject{t: t}
	_ = conn.Export(sni, sniPath, sniInterface)
	_ = conn.Export(menu, menuPath, menuIface)

	propsSpec := map[string]map[string]*prop.Prop{
		sniInterface: {
			"Category":   {Value: "ApplicationStatus", Writable: false, Emit: prop.EmitTrue},
			"Id":         {Value: "clipdrop", Writable: false, Emit: prop.EmitTrue},
			"Title":      {Value: "跨端快投", Writable: false, Emit: prop.EmitTrue},
			"Status":     {Value: "Active", Writable: false, Emit: prop.EmitTrue},
			"IconName":   {Value: "", Writable: false, Emit: prop.EmitTrue},
			"IconPixmap": {Value: []iconPixmap{{Width: 32, Height: 32, Data: iconARGB32NetworkOrder("connecting")}}, Writable: false, Emit: prop.EmitTrue},
			"ToolTip":    {Value: tooltipStruct{Title: "跨端快投", Body: tooltipBody}, Writable: false, Emit: prop.EmitTrue},
			"Menu":       {Value: menuPath, Writable: false, Emit: prop.EmitFalse},
			"ItemIsMenu": {Value: false, Writable: false, Emit: prop.EmitFalse},
		},
	}
	exportedProps, _ := prop.Export(conn, sniPath, propsSpec)
	t.mu.Lock()
	t.props = exportedProps
	t.mu.Unlock()
	_ = conn.Export(introspect.NewIntrospectable(&introspect.Node{
		Name: string(sniPath),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{Name: sniInterface, Methods: introspect.Methods(sni)},
		},
	}), sniPath, "org.freedesktop.DBus.Introspectable")

	menuPropsSpec := map[string]map[string]*prop.Prop{
		menuIface: {
			"Version":       {Value: uint32(3), Writable: false, Emit: prop.EmitFalse},
			"TextDirection": {Value: "ltr", Writable: false, Emit: prop.EmitFalse},
			"Status":        {Value: "normal", Writable: false, Emit: prop.EmitFalse},
		},
	}
	_, _ = prop.Export(conn, menuPath, menuPropsSpec)
	_ = conn.Export(introspect.NewIntrospectable(&introspect.Node{
		Name: string(menuPath),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{Name: menuIface, Methods: introspect.Methods(menu)},
		},
	}), menuPath, "org.freedesktop.DBus.Introspectable")

	watcher := conn.Object("org.kde.StatusNotifierWatcher", "/StatusNotifierWatcher")
	if call := watcher.Call("org.kde.StatusNotifierWatcher.RegisterStatusNotifierItem", 0, busName); call.Err != nil {
		// No StatusNotifierWatcher active (e.g. minimal WM); keep DBus alive for notifications until ctx cancels
		return call.Err
	}
	return nil
}

func (t *linuxTray) SetStatus(status, tooltip string) {
	t.mu.Lock()
	t.status = status
	t.tooltip = tooltip
	props := t.props
	conn := t.conn
	t.mu.Unlock()
	if props != nil && conn != nil {
		props.SetMust(sniInterface, "IconPixmap", []iconPixmap{{Width: 32, Height: 32, Data: iconARGB32NetworkOrder(status)}})
		props.SetMust(sniInterface, "ToolTip", tooltipStruct{Title: "跨端快投", Body: tooltip})
		_ = conn.Emit(sniPath, sniInterface+".NewIcon")
		_ = conn.Emit(sniPath, sniInterface+".NewToolTip")
	}
}

func (t *linuxTray) Notify(title, body string) {
	t.mu.Lock()
	conn := t.conn
	t.mu.Unlock()
	if conn != nil {
		obj := conn.Object("org.freedesktop.Notifications", "/org/freedesktop/Notifications")
		call := obj.Call(
			"org.freedesktop.Notifications.Notify",
			0,
			"ClipDrop",
			uint32(0),
			"",
			title,
			body,
			[]string{},
			map[string]dbus.Variant{},
			int32(3500),
		)
		if call.Err == nil {
			return
		}
	}
	if p, err := exec.LookPath("notify-send"); err == nil {
		_ = exec.Command(p, "-a", "跨端快投", title, body).Start()
	}
}

func (t *linuxTray) RunLoop(ctx context.Context) {
	<-ctx.Done()
}

func (t *linuxTray) Close() {
	t.mu.Lock()
	conn := t.conn
	t.conn = nil
	t.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}
