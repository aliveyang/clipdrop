//go:build linux

package clipboard

import (
	"strings"
	"testing"
	"time"
)

func TestRunClipboardCmdTimeout(t *testing.T) {
	start := time.Now()
	err := runClipboardCmd(150*time.Millisecond, "hello", "sh", "-c", "sleep 5")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout message, got: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected fast timeout, took %s", elapsed)
	}
}

func TestRunClipboardCmdSuccess(t *testing.T) {
	if err := runClipboardCmd(time.Second, "hello", "sh", "-c", "cat >/dev/null"); err != nil {
		t.Fatalf("expected success, got: %v", err)
	}
}

func TestRunClipboardOutputTimeout(t *testing.T) {
	start := time.Now()
	_, err := runClipboardOutput(150*time.Millisecond, "sh", "-c", "sleep 5")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout message, got: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected fast timeout, took %s", elapsed)
	}
}

func TestRunClipboardOutputSuccess(t *testing.T) {
	got, err := runClipboardOutput(time.Second, "sh", "-c", "printf hello")
	if err != nil {
		t.Fatalf("expected success, got: %v", err)
	}
	if got != "hello" {
		t.Fatalf("expected 'hello', got %q", got)
	}
}
