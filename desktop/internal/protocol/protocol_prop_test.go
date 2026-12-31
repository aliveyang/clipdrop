package protocol

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestPropertySanitizeFilenameSafety(t *testing.T) {
	const seed int64 = 20261231
	rng := rand.New(rand.NewSource(seed))

	corpus := []string{
		"../", `..\`, "CON", "prn.txt", "NUL", "COM1.log", "LPT9",
		"\x00", "\x1f", "\u202e", "\u200f", "<>:\"/\\|?*", "   ", "...",
		"normal.txt", "中文文件.tar.gz", "e\u0301clair.pdf",
	}

	existing := make(map[string]bool)
	for i := 0; i < 300; i++ {
		var b strings.Builder
		parts := 1 + rng.Intn(6)
		for p := 0; p < parts; p++ {
			b.WriteString(corpus[rng.Intn(len(corpus))])
		}
		if rng.Intn(5) == 0 {
			b.WriteString(strings.Repeat("测", 250))
			b.WriteString(".txt")
		}
		raw := b.String()
		safe := SanitizeFilename(raw, existing)

		if safe == "" || safe == "." || safe == ".." {
			t.Fatalf("seed=%d raw=%q produced unsafe name %q", seed, raw, safe)
		}
		if strings.ContainsAny(safe, `/\<>:"|?*`) {
			t.Fatalf("seed=%d raw=%q produced illegal char in %q", seed, raw, safe)
		}
		if utf8.RuneCountInString(safe) > MaxFilenameLength+16 {
			// Allow small suffix room for " (N)" dedup when existing collides.
			t.Fatalf("seed=%d raw=%q exceeded max rune length: %d", seed, raw, utf8.RuneCountInString(safe))
		}
		if existing[safe] {
			t.Fatalf("seed=%d collision: %q already in existing", seed, safe)
		}
		// Must stay strictly inside saveDir.
		joined := filepath.Join("C:\\safe", safe)
		if filepath.Dir(joined) != "C:\\safe" {
			t.Fatalf("seed=%d path escape: %q -> %q", seed, safe, joined)
		}
		existing[safe] = true
	}
}

func TestPropertyReplayGuardWindowAndDedup(t *testing.T) {
	const skew = 5 * time.Minute
	g := NewReplayGuard(skew)
	base := time.Unix(1_700_000_000, 0)

	// Insert > 100 distinct IDs to trigger periodic O(1) amortized cleanup.
	for i := 0; i < 150; i++ {
		id := fmt.Sprintf("msg-%06d", i)
		now := base.Add(time.Duration(i) * time.Second)
		if err := g.Check(id, now.UnixMilli(), now); err != nil {
			t.Fatalf("fresh msg %s rejected: %v", id, err)
		}
		// Immediate replay must fail.
		if err := g.Check(id, now.UnixMilli(), now); err != ErrReplayOrExpired {
			t.Fatalf("replayed msg %s not rejected: %v", id, err)
		}
	}

	// Out-of-window timestamps must fail.
	future := base.Add(skew + time.Second)
	if err := g.Check("msg-future-1", future.UnixMilli(), base); err != ErrReplayOrExpired {
		t.Fatalf("future msg should be rejected, got %v", err)
	}
	past := base.Add(-skew - time.Second)
	if err := g.Check("msg-past-1", past.UnixMilli(), base); err != ErrReplayOrExpired {
		t.Fatalf("past msg should be rejected, got %v", err)
	}

	// After skew+1s, an old msgId can be accepted again with a fresh timestamp.
	afterWindow := base.Add(skew + 2*time.Second)
	if err := g.Check("msg-000000", afterWindow.UnixMilli(), afterWindow); err != nil {
		t.Fatalf("expired msgId with fresh ts should be accepted after skew, got %v", err)
	}
}
