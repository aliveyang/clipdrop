//go:build !windows && !linux

package clipboard

import "fmt"

type otherWriter struct{}

func NewPlatformWriter() Writer { return &otherWriter{} }
func (o *otherWriter) WriteText(string) error {
	return fmt.Errorf("CLIPBOARD_ERROR: platform clipboard writer not implemented")
}
func (o *otherWriter) IsLocked() bool { return false }
func (o *otherWriter) Close()         {}
