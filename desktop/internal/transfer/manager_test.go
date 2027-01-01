package transfer

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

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

func TestManagerPauseResumeAndAbortCleanup(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir, 24, 1)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	content := []byte("0123456789abcdefghijXYZ")
	sum := sha256.Sum256(content)
	shaHex := hex.EncodeToString(sum[:])
	meta := protocol.PlaintextFileMeta{
		FileID:      "file_resume_001",
		Name:        "resumed.txt",
		Size:        int64(len(content)),
		ChunkSize:   10,
		TotalChunks: 3,
		SHA256:      shaHex,
	}

	if err := mgr.RegisterMeta(meta); err != nil {
		t.Fatalf("RegisterMeta: %v", err)
	}
	if _, _, err := mgr.WriteChunk(meta.FileID, 0, content[:10]); err != nil {
		t.Fatalf("WriteChunk 0: %v", err)
	}
	if _, _, err := mgr.WriteChunk(meta.FileID, 2, content[20:]); err != nil {
		t.Fatalf("WriteChunk 2: %v", err)
	}

	// Pause retains .part and .meta.json
	if !mgr.Pause(meta.FileID) {
		t.Fatal("expected Pause to return true")
	}
	partPath := filepath.Join(dir, ".clipdrop-parts", meta.FileID+".part")
	metaPath := filepath.Join(dir, ".clipdrop-parts", meta.FileID+".meta.json")
	if _, err := os.Stat(partPath); err != nil {
		t.Fatalf("expected .part retained after Pause: %v", err)
	}
	if _, err := os.Stat(metaPath); err != nil {
		t.Fatalf("expected .meta.json retained after Pause: %v", err)
	}

	gotIndices := mgr.ReceivedChunks(meta.FileID, meta.Size, meta.ChunkSize, meta.SHA256)
	if !reflect.DeepEqual(gotIndices, []int{0, 2}) {
		t.Fatalf("expected ReceivedChunks [0 2], got %v", gotIndices)
	}
	// Mismatched size or hash must not match
	if bad := mgr.ReceivedChunks(meta.FileID, meta.Size+1, meta.ChunkSize, meta.SHA256); bad != nil {
		t.Fatalf("expected nil for mismatched size, got %v", bad)
	}
	if bad := mgr.ReceivedChunks(meta.FileID, meta.Size, meta.ChunkSize, strings.Repeat("f", 64)); bad != nil {
		t.Fatalf("expected nil for mismatched sha256, got %v", bad)
	}

	// Resume: re-register matching meta and send ONLY missing chunk 1
	if err := mgr.RegisterMeta(meta); err != nil {
		t.Fatalf("RegisterMeta resume: %v", err)
	}
	done, finalPath, err := mgr.WriteChunk(meta.FileID, 1, content[10:20])
	if err != nil || !done {
		t.Fatalf("expected completion on chunk 1, got done=%v err=%v", done, err)
	}
	got, err := os.ReadFile(finalPath)
	if err != nil || string(got) != string(content) {
		t.Fatalf("resumed content mismatch: got=%q err=%v", string(got), err)
	}
	if _, err := os.Stat(partPath); !os.IsNotExist(err) {
		t.Fatalf("expected .part removed after completion")
	}
	if _, err := os.Stat(metaPath); !os.IsNotExist(err) {
		t.Fatalf("expected .meta.json removed after completion")
	}

	// Explicit Abort removes both .part and .meta.json immediately
	meta2 := meta
	meta2.FileID = "file_abort_0001"
	if err := mgr.RegisterMeta(meta2); err != nil {
		t.Fatalf("RegisterMeta abort: %v", err)
	}
	if _, _, err := mgr.WriteChunk(meta2.FileID, 0, content[:10]); err != nil {
		t.Fatalf("WriteChunk 0 abort: %v", err)
	}
	if !mgr.Abort(meta2.FileID) {
		t.Fatal("expected Abort to return true")
	}
	if _, err := os.Stat(filepath.Join(dir, ".clipdrop-parts", meta2.FileID+".part")); !os.IsNotExist(err) {
		t.Fatalf("expected .part deleted after Abort")
	}
	if _, err := os.Stat(filepath.Join(dir, ".clipdrop-parts", meta2.FileID+".meta.json")); !os.IsNotExist(err) {
		t.Fatalf("expected .meta.json deleted after Abort")
	}

	// Expired partial metadata is cleaned up by CleanupStaleParts
	meta3 := meta
	meta3.FileID = "file_stale_0001"
	if err := mgr.RegisterMeta(meta3); err != nil {
		t.Fatalf("RegisterMeta stale: %v", err)
	}
	mgr.Pause(meta3.FileID)
	removed, err := mgr.CleanupStaleParts(time.Now().Add(partialResumeTTL + time.Minute))
	if err != nil || removed == 0 {
		t.Fatalf("expected stale partial cleanup > 0, got removed=%d err=%v", removed, err)
	}
}
