package clipboard

import "sync"

type Writer interface {
	WriteText(text string) error
	IsLocked() bool
	Close()
}

// NoopWriter is used in automated E2E tests (--no-clipboard) so the user's real clipboard is never touched.
type NoopWriter struct {
	mu   sync.Mutex
	Last string
	All  []string
}

func (n *NoopWriter) WriteText(text string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.Last = text
	n.All = append(n.All, text)
	return nil
}

func (n *NoopWriter) IsLocked() bool { return false }
func (n *NoopWriter) Close()         {}
