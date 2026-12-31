//go:build darwin && !cgo

package tray

import (
	"context"
	"os/exec"
)

type darwinNoCGOTray struct{}

func New() Controller { return &darwinNoCGOTray{} }

func (n *darwinNoCGOTray) Start(context.Context, Callbacks) error { return nil }
func (n *darwinNoCGOTray) RunLoop(ctx context.Context)            { <-ctx.Done() }
func (n *darwinNoCGOTray) SetStatus(string, string)               {}
func (n *darwinNoCGOTray) Close()                                 {}

func (n *darwinNoCGOTray) Notify(title, body string) {
	if p, err := exec.LookPath("osascript"); err == nil {
		script := "on run argv\ndisplay notification (item 2 of argv) with title (item 1 of argv)\nend run"
		cmd := exec.Command(p, "-e", script, "--", title, body)
		if cmd.Start() == nil {
			go func() { _ = cmd.Wait() }()
		}
	}
}
