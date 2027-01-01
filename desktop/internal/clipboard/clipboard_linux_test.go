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

func TestParseLockedHint(t *testing.T) {
	if !parseLockedHint("yes\n") {
		t.Fatal("expected yes to be locked")
	}
	if parseLockedHint("no\n") {
		t.Fatal("expected no to be unlocked")
	}
	if parseLockedHint("") {
		t.Fatal("expected empty output to be unlocked")
	}
}

func TestParseUserSessionIDs(t *testing.T) {
	sample := `1 1000 yang -     2635 manager -    no  -
3 1000 yang seat0 6018 user    tty2 yes 16h ago
7 1001 bob  seat0 7000 user    tty3 no  -
`
	got := parseUserSessionIDs(sample, "1000")
	if len(got) != 1 || got[0] != "3" {
		t.Fatalf("expected [3], got %v", got)
	}
	if empty := parseUserSessionIDs("bad line\n", "1000"); len(empty) != 0 {
		t.Fatalf("expected empty slice, got %v", empty)
	}
}

func TestIsGraphicalSessionLocked(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want bool
	}{
		{"wayland locked", "Type=wayland\nActive=yes\nLockedHint=yes\n", true},
		{"x11 locked", "Type=x11\nActive=yes\nLockedHint=yes\n", true},
		{"wayland unlocked", "Type=wayland\nActive=yes\nLockedHint=no\n", false},
		{"inactive graphical", "Type=wayland\nActive=no\nLockedHint=yes\n", false},
		{"tty session", "Type=tty\nActive=yes\nLockedHint=yes\n", false},
		{"empty output", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isGraphicalSessionLocked(tc.out); got != tc.want {
				t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
			}
		})
	}
}
