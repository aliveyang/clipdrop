//go:build darwin

package transfer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestWriteMarkOfTheWebDarwin(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sample.txt")
	if err := os.WriteFile(p, []byte("hello"), 0o600); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	if err := writeMarkOfTheWeb(p); err != nil {
		t.Fatalf("writeMarkOfTheWeb failed: %v", err)
	}
	buf := make([]byte, 256)
	n, err := unix.Getxattr(p, "com.apple.quarantine", buf)
	if err != nil {
		t.Fatalf("getxattr com.apple.quarantine failed: %v", err)
	}
	got := string(buf[:n])
	if !strings.HasPrefix(got, "0081;") || !strings.HasSuffix(got, ";ClipDrop;") {
		t.Fatalf("unexpected quarantine xattr value: %q", got)
	}
}
