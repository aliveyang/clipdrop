package client

import (
	"errors"
	"strings"
	"testing"

	"clipdrop/desktop/internal/config"
)

type toggleLockWriter struct {
	locked bool
	writes []string
}

func (t *toggleLockWriter) WriteText(text string) error {
	t.writes = append(t.writes, text)
	return nil
}
func (t *toggleLockWriter) ReadText() (string, error)    { return "", nil }
func (t *toggleLockWriter) WriteFiles([]string) error    { return nil }
func (t *toggleLockWriter) IsLocked() bool               { return t.locked }
func (t *toggleLockWriter) SetLockCallback(func(bool))   {}
func (t *toggleLockWriter) Close()                       {}

func TestShouldFallbackFromLANTypedErrors(t *testing.T) {
	if shouldFallbackFromLAN(nil) {
		t.Fatal("nil error should not fallback")
	}
	if shouldFallbackFromLAN(ErrDeviceOffline) {
		t.Fatal("ErrDeviceOffline should not fallback")
	}
	if shouldFallbackFromLAN(&RateLimitError{Body: "limit"}) {
		t.Fatal("RateLimitError should not fallback")
	}
	if shouldFallbackFromLAN(&HTTPError{StatusCode: 403, Body: "forbidden"}) {
		t.Fatal("HTTP 403 should not fallback")
	}
	if !shouldFallbackFromLAN(&HTTPError{StatusCode: 502, Body: "bad gateway"}) {
		t.Fatal("HTTP 502 should fallback")
	}
	if !shouldFallbackFromLAN(errors.New("connection refused")) {
		t.Fatal("network error should fallback")
	}
}

func TestLockStatusSyncAndDiagnosticsRedaction(t *testing.T) {
	cfg, err := config.NewDefault("Test-Host", "https://clip.fangyangs.com", t.TempDir())
	if err != nil {
		t.Fatalf("NewDefault: %v", err)
	}
	tw := &toggleLockWriter{locked: true}
	cli, err := New(cfg, tw, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cli.setStatus("online")
	cli.lockBuf = []string{"hello", "world"}

	cli.flushLockQueueIfUnlocked()
	if cli.Status() != "locked" {
		t.Fatalf("expected locked status, got %s", cli.Status())
	}
	if len(tw.writes) != 0 {
		t.Fatalf("should not write while locked")
	}

	tw.locked = false
	cli.flushLockQueueIfUnlocked()
	if cli.Status() != "online" {
		t.Fatalf("expected online status after unlock, got %s", cli.Status())
	}
	if len(tw.writes) != 1 || tw.writes[0] != "hello\nworld" {
		t.Fatalf("unexpected flushed writes: %v", tw.writes)
	}

	diag := cli.Diagnostics()
	for _, secretKey := range []string{"key", "pcAuthToken", "pwaAuthToken", "roomId"} {
		if _, exists := diag[secretKey]; exists {
			t.Fatalf("diagnostics leaked sensitive field %q", secretKey)
		}
	}
	if strings.Contains(cli.cfg.Pairing.PCAuthToken, " ") {
		t.Fatal("unexpected token format")
	}
}
