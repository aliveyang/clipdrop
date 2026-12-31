package clipboard

import "sync"

type Writer interface {
	WriteText(text string) error
	ReadText() (string, error)
	WriteFiles(paths []string) error
	IsLocked() bool
	SetLockCallback(fn func(locked bool))
	Close()
}

// NoopWriter is used in automated E2E tests (--no-clipboard) so the user's real clipboard is never touched.
type NoopWriter struct {
	mu        sync.Mutex
	Last      string
	All       []string
	LastFiles []string
}

func (n *NoopWriter) WriteText(text string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.Last = text
	n.All = append(n.All, text)
	return nil
}

func (n *NoopWriter) ReadText() (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.Last, nil
}

func (n *NoopWriter) WriteFiles(paths []string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.LastFiles = append([]string(nil), paths...)
	if len(paths) > 0 {
		n.Last = paths[0]
	}
	return nil
}

func (n *NoopWriter) IsLocked() bool               { return false }
func (n *NoopWriter) SetLockCallback(func(bool))   {}
func (n *NoopWriter) Close()                       {}
