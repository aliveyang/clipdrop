//go:build !windows && !linux && !darwin

package clipboard

import "fmt"

type otherWriter struct{}

func NewPlatformWriter() Writer { return &otherWriter{} }
func (o *otherWriter) WriteText(string) error {
	return fmt.Errorf("CLIPBOARD_ERROR: platform clipboard writer not implemented")
}
func (o *otherWriter) ReadText() (string, error) {
	return "", fmt.Errorf("CLIPBOARD_ERROR: platform clipboard reader not implemented")
}
func (o *otherWriter) WriteFiles([]string) error {
	return fmt.Errorf("CLIPBOARD_ERROR: platform clipboard file writer not implemented")
}
func (o *otherWriter) IsLocked() bool             { return false }
func (o *otherWriter) SetLockCallback(func(bool)) {}
func (o *otherWriter) Close()                     {}
