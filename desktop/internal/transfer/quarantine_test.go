package transfer

import (
	"regexp"
	"testing"
	"time"
)

func TestFormatMacQuarantineValue(t *testing.T) {
	ts := time.Unix(0x6789abcd, 0)
	got := formatMacQuarantineValue(ts)
	want := "0081;6789abcd;ClipDrop;"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	re := regexp.MustCompile(`^0081;[0-9a-f]{8,};ClipDrop;$`)
	if !re.MatchString(formatMacQuarantineValue(time.Now())) {
		t.Fatalf("unexpected quarantine payload format: %q", formatMacQuarantineValue(time.Now()))
	}
}
