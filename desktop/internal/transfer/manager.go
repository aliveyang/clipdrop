package transfer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"clipdrop/desktop/internal/protocol"
)

var (
	ErrUnknownTransfer = errors.New("unknown fileId transfer")
	ErrHashMismatch    = errors.New("sha256 mismatch after assembly")
	ErrSizeMismatch    = errors.New("file size mismatch")
	ErrLimitExceeded   = errors.New("transfer exceeds safety limits")
)

const (
	maxTotalChunks     = 10000
	maxChunkSize       = 4 * 1024 * 1024 // 4 MiB hard cap per chunk
	maxActiveTransfers = 8
	partialResumeTTL   = 30 * time.Minute
)

type partialMeta struct {
	FileID         string `json:"fileId"`
	Name           string `json:"name"`
	Size           int64  `json:"size"`
	ChunkSize      int    `json:"chunkSize"`
	TotalChunks    int    `json:"totalChunks"`
	SHA256         string `json:"sha256"`
	ReceivedChunks []int  `json:"receivedChunks"`
	UpdatedAt      int64  `json:"updatedAt"`
}

type activeTransfer struct {
	meta       protocol.PlaintextFileMeta
	partPath   string
	metaPath   string
	file       *os.File
	received   []bool
	gotCount   int
	seqHash    hash.Hash
	nextSeqIdx int
}

type Manager struct {
	mu       sync.Mutex
	saveDir  string
	partDir  string
	active   map[string]*activeTransfer
	maxBytes int64
	ttl      time.Duration
}

func NewManager(saveDir string, ttlHours, maxMB int) (*Manager, error) {
	if ttlHours <= 0 {
		ttlHours = 24
	}
	if maxMB <= 0 {
		maxMB = 200
	}
	partDir := filepath.Join(saveDir, ".clipdrop-parts")
	if err := os.MkdirAll(saveDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(partDir, 0o700); err != nil {
		return nil, err
	}
	return &Manager{
		saveDir:  saveDir,
		partDir:  partDir,
		active:   make(map[string]*activeTransfer),
		maxBytes: int64(maxMB) * 1024 * 1024,
		ttl:      time.Duration(ttlHours) * time.Hour,
	}, nil
}

func (m *Manager) RegisterMeta(meta protocol.PlaintextFileMeta) error {
	if !protocol.IsValidFileID(meta.FileID) || meta.TotalChunks < 1 || meta.ChunkSize < 1 || meta.Size < 0 {
		return protocol.ErrInvalidEnvelope
	}
	if !protocol.IsValidSHA256Hex(meta.SHA256) {
		return protocol.ErrInvalidEnvelope
	}
	if meta.TotalChunks > maxTotalChunks || meta.ChunkSize > maxChunkSize || meta.Size > m.maxBytes {
		return ErrLimitExceeded
	}
	expectedMinChunks := int64(1)
	if meta.Size > 0 {
		expectedMinChunks = (meta.Size + int64(meta.ChunkSize) - 1) / int64(meta.ChunkSize)
	}
	if int64(meta.TotalChunks) != expectedMinChunks {
		return protocol.ErrInvalidEnvelope
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.active[meta.FileID]; ok {
		_ = old.file.Close()
		_ = os.Remove(old.partPath)
		_ = os.Remove(old.metaPath)
		delete(m.active, meta.FileID)
	} else if len(m.active) >= maxActiveTransfers {
		return ErrLimitExceeded
	}
	partPath := filepath.Join(m.partDir, meta.FileID+".part")
	metaPath := filepath.Join(m.partDir, meta.FileID+".meta.json")

	resuming := false
	received := make([]bool, meta.TotalChunks)
	gotCount := 0
	if pm, ok := m.loadMatchingPartialMetaLocked(meta.FileID, meta.Size, meta.ChunkSize, meta.SHA256, time.Now()); ok && pm.TotalChunks == meta.TotalChunks {
		for _, idx := range pm.ReceivedChunks {
			if idx >= 0 && idx < meta.TotalChunks && !received[idx] {
				received[idx] = true
				gotCount++
			}
		}
		if gotCount > 0 {
			resuming = true
		}
	}

	flags := os.O_CREATE | os.O_RDWR
	if !resuming {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(partPath, flags, 0o600)
	if err != nil {
		return err
	}
	var seqH hash.Hash
	if !resuming {
		seqH = sha256.New()
	}
	tr := &activeTransfer{
		meta:     meta,
		partPath: partPath,
		metaPath: metaPath,
		file:     f,
		received: received,
		gotCount: gotCount,
		seqHash:  seqH,
	}
	m.active[meta.FileID] = tr
	m.savePartialMetaLocked(tr)
	return nil
}

func (m *Manager) loadMatchingPartialMetaLocked(fileID string, size int64, chunkSize int, sha256Hex string, now time.Time) (*partialMeta, bool) {
	if !protocol.IsValidFileID(fileID) {
		return nil, false
	}
	metaPath := filepath.Join(m.partDir, fileID+".meta.json")
	partPath := filepath.Join(m.partDir, fileID+".part")
	if _, err := os.Stat(partPath); err != nil {
		return nil, false
	}
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, false
	}
	var pm partialMeta
	if err := json.Unmarshal(raw, &pm); err != nil {
		return nil, false
	}
	if pm.FileID != fileID || pm.Size != size || pm.ChunkSize != chunkSize {
		return nil, false
	}
	if sha256Hex != "" && pm.SHA256 != "" && !strings.EqualFold(pm.SHA256, sha256Hex) {
		return nil, false
	}
	if pm.UpdatedAt <= 0 || now.Sub(time.UnixMilli(pm.UpdatedAt)) > partialResumeTTL {
		return nil, false
	}
	return &pm, true
}

func (m *Manager) savePartialMetaLocked(tr *activeTransfer) {
	if tr == nil || tr.metaPath == "" {
		return
	}
	indices := make([]int, 0, tr.gotCount)
	for i, got := range tr.received {
		if got {
			indices = append(indices, i)
		}
	}
	pm := partialMeta{
		FileID:         tr.meta.FileID,
		Name:           tr.meta.Name,
		Size:           tr.meta.Size,
		ChunkSize:      tr.meta.ChunkSize,
		TotalChunks:    tr.meta.TotalChunks,
		SHA256:         tr.meta.SHA256,
		ReceivedChunks: indices,
		UpdatedAt:      time.Now().UnixMilli(),
	}
	data, err := json.Marshal(pm)
	if err != nil {
		return
	}
	tmpPath := tr.metaPath + ".tmp"
	if os.WriteFile(tmpPath, data, 0o600) == nil {
		_ = os.Rename(tmpPath, tr.metaPath)
	}
}

// WriteChunk writes plaintext bytes at offset = chunkIndex * chunkSize using WriteAt
// so out-of-order / concurrent chunks reassemble accurately. SHA-256 is computed only
// after all chunks are present on disk (outside the manager mutex).
func (m *Manager) WriteChunk(fileID string, chunkIndex int, plaintext []byte) (done bool, finalPath string, err error) {
	m.mu.Lock()
	tr, ok := m.active[fileID]
	if !ok {
		m.mu.Unlock()
		return false, "", ErrUnknownTransfer
	}
	if chunkIndex < 0 || chunkIndex >= tr.meta.TotalChunks {
		m.mu.Unlock()
		return false, "", protocol.ErrInvalidEnvelope
	}
	offset := int64(chunkIndex) * int64(tr.meta.ChunkSize)
	expectedLen := int64(tr.meta.ChunkSize)
	if chunkIndex == tr.meta.TotalChunks-1 {
		expectedLen = tr.meta.Size - offset
	}
	if int64(len(plaintext)) != expectedLen {
		m.mu.Unlock()
		return false, "", ErrSizeMismatch
	}
	if tr.received[chunkIndex] {
		m.mu.Unlock()
		return false, "", nil
	}
	if _, err := tr.file.WriteAt(plaintext, offset); err != nil {
		m.mu.Unlock()
		return false, "", err
	}
	tr.received[chunkIndex] = true
	tr.gotCount++
	if tr.seqHash != nil {
		if chunkIndex == tr.nextSeqIdx {
			_, _ = tr.seqHash.Write(plaintext)
			tr.nextSeqIdx++
		} else {
			// Out-of-order chunk arrived: fall back to full-file disk SHA-256 on finalize.
			tr.seqHash = nil
		}
	}
	if tr.gotCount < tr.meta.TotalChunks {
		m.savePartialMetaLocked(tr)
		m.mu.Unlock()
		return false, "", nil
	}
	// Detach from active map before slow disk sync / SHA-256 / rename
	var fastHex string
	if tr.seqHash != nil && tr.nextSeqIdx == tr.meta.TotalChunks {
		fastHex = hex.EncodeToString(tr.seqHash.Sum(nil))
	}
	delete(m.active, fileID)
	m.mu.Unlock()

	// All chunks received: finalize file and verify full SHA-256 from disk
	if err := tr.file.Sync(); err != nil {
		_ = tr.file.Close()
		_ = os.Remove(tr.partPath)
		_ = os.Remove(tr.metaPath)
		return false, "", err
	}
	if err := tr.file.Close(); err != nil {
		_ = os.Remove(tr.partPath)
		_ = os.Remove(tr.metaPath)
		return false, "", err
	}

	info, err := os.Stat(tr.partPath)
	if err != nil {
		_ = os.Remove(tr.metaPath)
		return false, "", err
	}
	if info.Size() != tr.meta.Size {
		_ = os.Remove(tr.partPath)
		_ = os.Remove(tr.metaPath)
		return false, "", fmt.Errorf("%w: got %d want %d", ErrSizeMismatch, info.Size(), tr.meta.Size)
	}

	actualHex := fastHex
	if actualHex == "" {
		actualHex, err = fileSHA256Hex(tr.partPath)
		if err != nil {
			_ = os.Remove(tr.partPath)
			_ = os.Remove(tr.metaPath)
			return false, "", err
		}
	}
	if !strings.EqualFold(actualHex, tr.meta.SHA256) {
		_ = os.Remove(tr.partPath)
		_ = os.Remove(tr.metaPath)
		return false, "", fmt.Errorf("%w: got %s want %s", ErrHashMismatch, actualHex, tr.meta.SHA256)
	}

	existing := make(map[string]bool)
	entries, err := os.ReadDir(m.saveDir)
	if err == nil {
		for _, e := range entries {
			existing[e.Name()] = true
		}
	}
	safeName := protocol.SanitizeFilename(tr.meta.Name, existing)
	destPath := filepath.Join(m.saveDir, safeName)
	if err := os.Rename(tr.partPath, destPath); err != nil {
		_ = os.Remove(tr.partPath)
		_ = os.Remove(tr.metaPath)
		return false, "", err
	}
	_ = os.Remove(tr.metaPath)
	_ = writeMarkOfTheWeb(destPath)
	return true, destPath, nil
}

func (m *Manager) CleanupStaleParts(now time.Time) (int, error) {
	m.mu.Lock()
	activePaths := make(map[string]bool, len(m.active))
	for _, tr := range m.active {
		activePaths[tr.partPath] = true
	}
	m.mu.Unlock()

	entries, err := os.ReadDir(m.partDir)
	if err != nil {
		return 0, err
	}
	type partInfo struct {
		path    string
		modTime time.Time
		size    int64
	}
	var kept []partInfo
	var total int64
	removed := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		p := filepath.Join(m.partDir, name)
		if strings.HasSuffix(name, ".meta.json") {
			fileID := strings.TrimSuffix(name, ".meta.json")
			partPath := filepath.Join(m.partDir, fileID+".part")
			if activePaths[partPath] {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			_, partErr := os.Stat(partPath)
			if partErr != nil || now.Sub(info.ModTime()) > partialResumeTTL {
				_ = os.Remove(p)
				_ = os.Remove(partPath)
				removed++
			}
			continue
		}
		if !strings.HasSuffix(name, ".part") {
			continue
		}
		if activePaths[p] {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		metaPath := strings.TrimSuffix(p, ".part") + ".meta.json"
		if now.Sub(info.ModTime()) > m.ttl {
			if os.Remove(p) == nil {
				removed++
			}
			_ = os.Remove(metaPath)
			continue
		}
		total += info.Size()
		kept = append(kept, partInfo{path: p, modTime: info.ModTime(), size: info.Size()})
	}
	if total > m.maxBytes {
		sort.Slice(kept, func(i, j int) bool { return kept[i].modTime.Before(kept[j].modTime) })
		for _, pi := range kept {
			if total <= m.maxBytes {
				break
			}
			if os.Remove(pi.path) == nil {
				total -= pi.size
				removed++
				_ = os.Remove(strings.TrimSuffix(pi.path, ".part") + ".meta.json")
			}
		}
	}
	return removed, nil
}

// ReceivedCount returns the deduplicated number of received chunks for an active transfer.
func (m *Manager) ReceivedCount(fileID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tr, ok := m.active[fileID]; ok {
		return tr.gotCount
	}
	return 0
}

// ReceivedChunks returns sorted persisted chunk indices matching the given offer metadata,
// or nil if no fresh resumable partial transfer exists.
func (m *Manager) ReceivedChunks(fileID string, size int64, chunkSize int, sha256Hex string) []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tr, ok := m.active[fileID]; ok {
		if tr.meta.Size == size && tr.meta.ChunkSize == chunkSize &&
			(sha256Hex == "" || tr.meta.SHA256 == "" || strings.EqualFold(tr.meta.SHA256, sha256Hex)) {
			out := make([]int, 0, tr.gotCount)
			for i, got := range tr.received {
				if got {
					out = append(out, i)
				}
			}
			return out
		}
		return nil
	}
	pm, ok := m.loadMatchingPartialMetaLocked(fileID, size, chunkSize, sha256Hex, time.Now())
	if !ok || len(pm.ReceivedChunks) == 0 {
		return nil
	}
	out := make([]int, 0, len(pm.ReceivedChunks))
	seen := make(map[int]bool, len(pm.ReceivedChunks))
	for _, idx := range pm.ReceivedChunks {
		if idx >= 0 && idx < pm.TotalChunks && !seen[idx] {
			seen[idx] = true
			out = append(out, idx)
		}
	}
	sort.Ints(out)
	return out
}

// Pause closes an active transfer's file handle while keeping .part and .meta.json
// on disk so a subsequent resume can skip already-received chunks.
func (m *Manager) Pause(fileID string) bool {
	m.mu.Lock()
	tr, ok := m.active[fileID]
	if ok {
		m.savePartialMetaLocked(tr)
		delete(m.active, fileID)
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	_ = tr.file.Sync()
	_ = tr.file.Close()
	return true
}

// Abort explicitly cancels a transfer and deletes both .part and .meta.json immediately.
func (m *Manager) Abort(fileID string) bool {
	m.mu.Lock()
	tr, ok := m.active[fileID]
	if ok {
		delete(m.active, fileID)
	}
	m.mu.Unlock()
	partPath := filepath.Join(m.partDir, fileID+".part")
	metaPath := filepath.Join(m.partDir, fileID+".meta.json")
	if ok {
		_ = tr.file.Close()
		partPath = tr.partPath
		metaPath = tr.metaPath
	}
	remPart := os.Remove(partPath)
	remMeta := os.Remove(metaPath)
	return ok || remPart == nil || remMeta == nil
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, tr := range m.active {
		_ = tr.file.Close()
		delete(m.active, id)
	}
}

func fileSHA256Hex(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
