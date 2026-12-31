//go:build !windows && !linux && !darwin

package singleinstance

type noopLock struct{}

func Acquire(string) (Lock, bool)     { return &noopLock{}, true }
func (n *noopLock) SaveWakeURL(string) {}
func (n *noopLock) Release()          {}
