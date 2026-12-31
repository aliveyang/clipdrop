package transfer

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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
)

type activeTransfer struct {
	meta     protocol.PlaintextFileMeta
	partPath string
	file     *os.File
	received []bool
	gotCount int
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
	if meta.FileID == "" || meta.TotalChunks < 1 || meta.ChunkSize < 1 || meta.Size < 0 {
		return protocol.ErrInvalidEnvelope
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.active[meta.FileID]; ok {
		_ = old.file.Close()
		_ = os.Remove(old.partPath)
	}
	partPath := filepath.Join(m.partDir, meta.FileID+".part")
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	m.active[meta.FileID] = &activeTransfer{
		meta:     meta,
		partPath: partPath,
		file:     f,
		received: make([]bool, meta.TotalChunks),
	}
	return nil
}

// WriteChunk writes plaintext bytes at offset = chunkIndex * chunkSize using WriteAt
// so out-of-order / concurrent chunks reassemble accurately. SHA-256 is computed only
// after all chunks are present on disk.
func (m *Manager) WriteChunk(fileID string, chunkIndex int, plaintext []byte) (done bool, finalPath string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tr, ok := m.active[fileID]
	if !ok {
		return false, "", ErrUnknownTransfer
	}
	if chunkIndex < 0 || chunkIndex >= tr.meta.TotalChunks {
		return false, "", protocol.ErrInvalidEnvelope
	}
	offset := int64(chunkIndex) * int64(tr.meta.ChunkSize)
	if _, err := tr.file.WriteAt(plaintext, offset); err != nil {
		return false, "", err
	}
	if !tr.received[chunkIndex] {
		tr.received[chunkIndex] = true
		tr.gotCount++
	}
	if tr.gotCount < tr.meta.TotalChunks {
		return false, "", nil
	}

	// All chunks received: finalize file and verify full SHA-256 from disk
	if err := tr.file.Sync(); err != nil {
		return false, "", err
	}
	if err := tr.file.Close(); err != nil {
		return false, "", err
	}
	delete(m.active, fileID)

	info, err := os.Stat(tr.partPath)
	if err != nil {
		return false, "", err
	}
	if info.Size() != tr.meta.Size {
		_ = os.Remove(tr.partPath)
		return false, "", fmt.Errorf("%w: got %d want %d", ErrSizeMismatch, info.Size(), tr.meta.Size)
	}

	actualHex, err := fileSHA256Hex(tr.partPath)
	if err != nil {
		_ = os.Remove(tr.partPath)
		return false, "", err
	}
	if tr.meta.SHA256 != "" && !strings.EqualFold(actualHex, tr.meta.SHA256) {
		_ = os.Remove(tr.partPath)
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
		return false, "", err
	}
	_ = writeMarkOfTheWeb(destPath)
	return true, destPath, nil
}

func (m *Manager) CleanupStaleParts(now time.Time) (int, error) {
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
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".part") {
			continue
		}
		p := filepath.Join(m.partDir, e.Name())
		info, err := e.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) > m.ttl {
			if os.Remove(p) == nil {
				removed++
			}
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
			}
		}
	}
	return removed, nil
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
