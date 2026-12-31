package tray

import "context"

type Callbacks struct {
	OnOpenUI        func()
	OnSendClipboard func()
	OnOpenDir       func()
	OnToggleDND     func()
	OnToggleAuto    func()
	OnQuit          func()
	IsDND           func() bool
	IsAutostart     func() bool
}

type Controller interface {
	Start(ctx context.Context, cb Callbacks) error
	SetStatus(status, tooltip string)
	Notify(title, body string)
	Close()
}
