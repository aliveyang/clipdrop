//go:build !windows && !linux && !darwin

package tray

import "context"

type noopTray struct{}

func New() Controller                                       { return &noopTray{} }
func (n *noopTray) Start(context.Context, Callbacks) error  { return nil }
func (n *noopTray) RunLoop(ctx context.Context)             { <-ctx.Done() }
func (n *noopTray) SetStatus(string, string)                {}
func (n *noopTray) Notify(string, string)                   {}
func (n *noopTray) Close()                                  {}
