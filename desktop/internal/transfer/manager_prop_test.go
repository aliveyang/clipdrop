package transfer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"clipdrop/desktop/internal/protocol"
)

func TestPropertyOutOfOrderDuplicateAndEdgeAssembly(t *testing.T) {
	const seed int64 = 20261231
	rng := rand.New(rand.NewSource(seed))

	dir := t.TempDir()
	mgr, err := NewManager(dir, 24, 16)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	// Cover explicit edge sizes + 60 random sizes/chunkSizes.
	sizes := []int{0, 1, 2, 15, 16, 17, 1023, 1024, 1025}
	for i := 0; i < 60; i++ {
		sizes = append(sizes, rng.Intn(64*1024))
	}

	for caseIdx, size := range sizes {
		content := make([]byte, size)
		_, _ = rng.Read(content)
		chunkSize := 1 + rng.Intn(4096)
		totalChunks := 1
		if size > 0 {
			totalChunks = (size + chunkSize - 1) / chunkSize
		}
		sum := sha256.Sum256(content)
		fileID := fmt.Sprintf("prop_file_%04d", caseIdx)
		meta := protocol.PlaintextFileMeta{
			FileID:      fileID,
			Name:        fmt.Sprintf("f_%d.bin", caseIdx),
			Size:        int64(size),
			ChunkSize:   chunkSize,
			TotalChunks: totalChunks,
			SHA256:      hex.EncodeToString(sum[:]),
		}
		if err := mgr.RegisterMeta(meta); err != nil {
			t.Fatalf("seed=%d case=%d RegisterMeta: %v", seed, caseIdx, err)
		}

		// Build shuffled chunk indices with ~25% duplicates.
		order := rng.Perm(totalChunks)
		var delivery []int
		for _, idx := range order {
			delivery = append(delivery, idx)
			if rng.Intn(4) == 0 {
				delivery = append(delivery, idx)
			}
		}

		var completed bool
		var finalPath string
		seen := make(map[int]bool, totalChunks)
		for _, idx := range delivery {
			start := idx * chunkSize
			end := start + chunkSize
			if end > size {
				end = size
			}
			chunk := content[start:end]
			if completed {
				// Already finalized; further duplicate chunks should fail with ErrUnknownTransfer.
				if _, _, err := mgr.WriteChunk(fileID, idx, chunk); !errors.Is(err, ErrUnknownTransfer) {
					t.Fatalf("seed=%d case=%d expected ErrUnknownTransfer after done, got %v", seed, caseIdx, err)
				}
				continue
			}
			done, fp, err := mgr.WriteChunk(fileID, idx, chunk)
			if err != nil {
				t.Fatalf("seed=%d case=%d idx=%d WriteChunk: %v", seed, caseIdx, idx, err)
			}
			seen[idx] = true
			if !done {
				if got := mgr.ReceivedCount(fileID); got != len(seen) {
					t.Fatalf("seed=%d case=%d ReceivedCount=%d want %d", seed, caseIdx, got, len(seen))
				}
			} else {
				completed = true
				finalPath = fp
			}
		}
		if !completed {
			t.Fatalf("seed=%d case=%d did not complete", seed, caseIdx)
		}
		got, err := os.ReadFile(finalPath)
		if err != nil {
			t.Fatalf("seed=%d case=%d read final: %v", seed, caseIdx, err)
		}
		if !bytes.Equal(got, content) {
			t.Fatalf("seed=%d case=%d assembled bytes mismatch (len %d vs %d)", seed, caseIdx, len(got), len(content))
		}
		_ = os.Remove(finalPath)
	}

	// Invariant: no leftover .part files.
	parts, err := os.ReadDir(filepath.Join(dir, ".clipdrop-parts"))
	if err != nil {
		t.Fatalf("ReadDir parts: %v", err)
	}
	if len(parts) != 0 {
		t.Fatalf("expected 0 leftover .part files, got %d", len(parts))
	}
}

func TestInvariantsRejectEmptyHashShortMidChunkAndHashMismatch(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir, 24, 16)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	// 1. Empty or malformed SHA256 must be rejected.
	for _, badSHA := range []string{"", "not-a-hash", "1234", "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"} {
		err := mgr.RegisterMeta(protocol.PlaintextFileMeta{
			FileID:      "bad_sha_0001",
			Name:        "a.bin",
			Size:        10,
			ChunkSize:   10,
			TotalChunks: 1,
			SHA256:      badSHA,
		})
		if !errors.Is(err, protocol.ErrInvalidEnvelope) {
			t.Fatalf("badSHA=%q expected ErrInvalidEnvelope, got %v", badSHA, err)
		}
	}

	// 2. Non-final chunk shorter than ChunkSize must be rejected (no sparse hole).
	content := bytes.Repeat([]byte("A"), 100)
	sum := sha256.Sum256(content)
	meta := protocol.PlaintextFileMeta{
		FileID:      "short_mid_0001",
		Name:        "mid.bin",
		Size:        100,
		ChunkSize:   50,
		TotalChunks: 2,
		SHA256:      hex.EncodeToString(sum[:]),
	}
	if err := mgr.RegisterMeta(meta); err != nil {
		t.Fatalf("RegisterMeta: %v", err)
	}
	if _, _, err := mgr.WriteChunk(meta.FileID, 0, []byte("short")); !errors.Is(err, ErrSizeMismatch) {
		t.Fatalf("expected ErrSizeMismatch for short non-final chunk, got %v", err)
	}
	mgr.Abort(meta.FileID)

	// 3. Corrupted payload must fail with ErrHashMismatch and remove .part file.
	badMeta := meta
	badMeta.FileID = "bad_hash_0002"
	if err := mgr.RegisterMeta(badMeta); err != nil {
		t.Fatalf("RegisterMeta bad: %v", err)
	}
	if _, _, err := mgr.WriteChunk(badMeta.FileID, 0, bytes.Repeat([]byte("A"), 50)); err != nil {
		t.Fatalf("chunk 0: %v", err)
	}
	if _, _, err := mgr.WriteChunk(badMeta.FileID, 1, bytes.Repeat([]byte("B"), 50)); !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("expected ErrHashMismatch, got %v", err)
	}

	parts, err := os.ReadDir(filepath.Join(dir, ".clipdrop-parts"))
	if err != nil {
		t.Fatalf("ReadDir parts: %v", err)
	}
	if len(parts) != 0 {
		t.Fatalf("expected 0 leftover .part files after hash mismatch, got %d", len(parts))
	}
}
