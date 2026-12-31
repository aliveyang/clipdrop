package transfer

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"testing"

	"clipdrop/desktop/internal/protocol"
)

func TestManagerSafetyLimitsAndOutOfOrderAssembly(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir, 24, 1) // 1 MiB cap
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	// 1. Reject invalid fileId (path traversal attempt)
	if err := mgr.RegisterMeta(protocol.PlaintextFileMeta{
		FileID:      "../evil",
		Name:        "a.txt",
		Size:        10,
		ChunkSize:   10,
		TotalChunks: 1,
	}); !errors.Is(err, protocol.ErrInvalidEnvelope) {
		t.Fatalf("expected ErrInvalidEnvelope for bad fileId, got %v", err)
	}

	// 2. Reject excessive totalChunks / size over maxBytes
	if err := mgr.RegisterMeta(protocol.PlaintextFileMeta{
		FileID:      "file_over_limit_1",
		Name:        "big.bin",
		Size:        2 * 1024 * 1024,
		ChunkSize:   1024,
		TotalChunks: 2048,
		SHA256:      "0000000000000000000000000000000000000000000000000000000000000000",
	}); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("expected ErrLimitExceeded, got %v", err)
	}

	// 3. Valid out-of-order 3-chunk assembly
	content := []byte("0123456789abcdefghijXYZ")
	sum := sha256.Sum256(content)
	meta := protocol.PlaintextFileMeta{
		FileID:      "file_valid_0001",
		Name:        "hello.txt",
		Size:        int64(len(content)),
		ChunkSize:   10,
		TotalChunks: 3,
		SHA256:      hex.EncodeToString(sum[:]),
	}
	if err := mgr.RegisterMeta(meta); err != nil {
		t.Fatalf("RegisterMeta: %v", err)
	}

	// Reject out-of-bounds chunk payload
	if _, _, err := mgr.WriteChunk(meta.FileID, 2, []byte("TOO_LONG_FOR_LAST_CHUNK")); !errors.Is(err, ErrSizeMismatch) {
		t.Fatalf("expected ErrSizeMismatch for overflowing last chunk, got %v", err)
	}

	if done, _, err := mgr.WriteChunk(meta.FileID, 2, content[20:]); err != nil || done {
		t.Fatalf("chunk 2 unexpected: done=%v err=%v", done, err)
	}
	if done, _, err := mgr.WriteChunk(meta.FileID, 0, content[:10]); err != nil || done {
		t.Fatalf("chunk 0 unexpected: done=%v err=%v", done, err)
	}
	done, finalPath, err := mgr.WriteChunk(meta.FileID, 1, content[10:20])
	if err != nil || !done {
		t.Fatalf("chunk 1 expected completion, got done=%v err=%v", done, err)
	}
	got, err := os.ReadFile(finalPath)
	if err != nil {
		t.Fatalf("read final file: %v", err)
	}
	if string(got) != string(content) {
		t.Fatalf("content mismatch: got %q want %q", string(got), string(content))
	}
}
