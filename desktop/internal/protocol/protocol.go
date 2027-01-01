package protocol

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	Version           = 1
	MaxReplaySkew     = 5 * time.Minute
	MaxFilenameLength = 180
	FallbackFilename  = "file"
)

func IsValidFileID(id string) bool { return reFileID.MatchString(id) }

func IsValidSHA256Hex(s string) bool { return reSHA256Hex.MatchString(s) }

var (
	ErrInvalidEnvelope = errors.New("INVALID_ENVELOPE")
	ErrDecryptFailed   = errors.New("DECRYPT_FAILED")
	ErrReplayOrExpired = errors.New("REPLAY_OR_EXPIRED")

	reRoomID        = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
	reMsgID         = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	reFileID        = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	reSHA256Hex     = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	reCtrlAndBidi   = regexp.MustCompile("[\x00-\x1f\x7f\u200e\u200f\u202a-\u202e\u2066-\u2069]")
	reWinIllegal    = regexp.MustCompile(`[<>:"/\\|?*]`)
	reWinReserved   = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9])(\..*)?$`)
	reTrailingDotSp = regexp.MustCompile(`[. ]+$`)
)

type Envelope struct {
	V           int    `json:"v"`
	Type        string `json:"type"`
	RoomID      string `json:"roomId"`
	MsgID       string `json:"msgId"`
	Ts          int64  `json:"ts"`
	DeviceID       string `json:"deviceId,omitempty"`
	TargetDeviceID string `json:"targetDeviceId,omitempty"`
	IV          string `json:"iv,omitempty"`
	Ciphertext  string `json:"ciphertext,omitempty"`
	ChunkIndex  int    `json:"chunkIndex,omitempty"`
	TotalChunks int    `json:"totalChunks,omitempty"`
	FileID      string `json:"fileId,omitempty"`
	Status      string `json:"status,omitempty"`
	Code        string `json:"code,omitempty"`
}

type PlaintextText struct {
	Text      string `json:"text"`
	Format    string `json:"format"`
	CreatedTs int64  `json:"createdTs"`
}

type PlaintextFileMeta struct {
	FileID      string `json:"fileId"`
	Name        string `json:"name"`
	Mime        string `json:"mime"`
	Size        int64  `json:"size"`
	ChunkSize   int    `json:"chunkSize"`
	TotalChunks int    `json:"totalChunks"`
	SHA256      string `json:"sha256"`
	CreatedTs   int64  `json:"createdTs"`
}

type PlaintextFileOffer struct {
	FileID         string `json:"fileId"`
	Name           string `json:"name"`
	Mime           string `json:"mime"`
	Size           int64  `json:"size"`
	ChunkSize      int    `json:"chunkSize"`
	TotalChunks    int    `json:"totalChunks"`
	SHA256         string `json:"sha256"`
	SenderDeviceID string `json:"senderDeviceId"`
	SenderName     string `json:"senderName"`
	CreatedTs      int64  `json:"createdTs"`
	ExpiresAt      int64  `json:"expiresAt"`
}

type PlaintextFileAccept struct {
	FileID           string `json:"fileId"`
	ReceiverDeviceID string `json:"receiverDeviceId"`
	ReceiverName     string `json:"receiverName"`
	ReceivedChunks   []int  `json:"receivedChunks,omitempty"`
}

type PlaintextFileCancel struct {
	FileID string `json:"fileId"`
	Reason string `json:"reason,omitempty"`
}

func MakeAAD(roomID, msgType, msgID, fileID string, chunkIndex int, ts int64) string {
	if fileID == "" {
		fileID = "-"
	}
	return fmt.Sprintf("v1|%s|%s|%s|%s|%d|%d", roomID, msgType, msgID, fileID, chunkIndex, ts)
}

func ValidateEnvelope(e *Envelope) error {
	if e == nil || e.V != Version {
		return ErrInvalidEnvelope
	}
	if !reRoomID.MatchString(e.RoomID) || !reMsgID.MatchString(e.MsgID) || e.Ts < 0 {
		return ErrInvalidEnvelope
	}
	if e.Type == "file-offer" || e.Type == "file-accept" || e.Type == "file-cancel" || e.Type == "file-meta" || e.Type == "file-chunk" {
		if !reFileID.MatchString(e.FileID) {
			return ErrInvalidEnvelope
		}
	}
	if e.Type == "file-chunk" {
		if e.ChunkIndex < 0 || e.TotalChunks < 1 || e.ChunkIndex >= e.TotalChunks {
			return ErrInvalidEnvelope
		}
	}
	return nil
}

func EncryptGCM(key, plaintext []byte, aad string) (iv, ctTag []byte, err error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	iv = make([]byte, gcm.NonceSize())
	if _, err := rand.Read(iv); err != nil {
		return nil, nil, err
	}
	ctTag = gcm.Seal(nil, iv, plaintext, []byte(aad))
	return iv, ctTag, nil
}

func DecryptGCM(key, iv, ctTag []byte, aad string) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	plain, err := gcm.Open(nil, iv, ctTag, []byte(aad))
	if err != nil {
		return nil, ErrDecryptFailed
	}
	return plain, nil
}

// DecodeBinaryWSFrame decodes the relay's binary file-chunk frame:
// [4-byte big-endian metaLen][UTF-8 JSON meta][raw AES-GCM ciphertext+tag].
func DecodeBinaryWSFrame(frame []byte) (*Envelope, []byte, error) {
	if len(frame) < 4+16 {
		return nil, nil, ErrInvalidEnvelope
	}
	metaLen := binary.BigEndian.Uint32(frame[:4])
	if metaLen == 0 || uint64(4)+uint64(metaLen) > uint64(len(frame)) {
		return nil, nil, ErrInvalidEnvelope
	}
	var env Envelope
	if err := json.Unmarshal(frame[4:4+metaLen], &env); err != nil {
		return nil, nil, ErrInvalidEnvelope
	}
	if err := ValidateEnvelope(&env); err != nil {
		return nil, nil, err
	}
	return &env, frame[4+metaLen:], nil
}

func DecodeIV(ivB64 string) ([]byte, error) {
	iv, err := base64.RawURLEncoding.DecodeString(ivB64)
	if err != nil || len(iv) != 12 {
		return nil, ErrInvalidEnvelope
	}
	return iv, nil
}

func DecodeCiphertext(ctB64 string) ([]byte, error) {
	ct, err := base64.RawURLEncoding.DecodeString(ctB64)
	if err != nil || len(ct) < 16 {
		return nil, ErrInvalidEnvelope
	}
	return ct, nil
}

// SanitizeFilename applies cross-platform hardening rules matching protocol/vectors/filename-sanitize.json.
func SanitizeFilename(input string, existing map[string]bool) string {
	slashNorm := strings.ReplaceAll(input, `\`, `/`)
	name := path.Base(slashNorm)
	if name == "." || name == "/" {
		name = ""
	}
	// Basic combining-acute normalization for common NFD macOS/iOS filenames without external deps.
	replacer := strings.NewReplacer(
		"e\u0301", "\u00e9",
		"a\u0301", "\u00e1",
		"i\u0301", "\u00ed",
		"o\u0301", "\u00f3",
		"u\u0301", "\u00fa",
		"n\u0303", "\u00f1",
	)
	name = replacer.Replace(name)
	name = reCtrlAndBidi.ReplaceAllString(name, "")
	name = reWinIllegal.ReplaceAllString(name, "_")
	name = strings.TrimSpace(name)
	name = reTrailingDotSp.ReplaceAllString(name, "")
	if name == "" {
		name = FallbackFilename
	}
	if reWinReserved.MatchString(name) {
		name = "_" + name
	}
	if utf8.RuneCountInString(name) > MaxFilenameLength {
		ext := path.Ext(name)
		stem := strings.TrimSuffix(name, ext)
		allowed := MaxFilenameLength - utf8.RuneCountInString(ext)
		if allowed < 1 {
			allowed = 1
		}
		runes := []rune(stem)
		name = string(runes[:allowed]) + ext
	}
	if len(existing) == 0 || !existing[name] {
		return name
	}
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; i < 10000; i++ {
		cand := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if !existing[cand] {
			return cand
		}
	}
	return fmt.Sprintf("%s (%d)%s", stem, time.Now().UnixNano(), ext)
}

// ReplayGuard enforces a ±5min transport timestamp window and msgId deduplication.
type ReplayGuard struct {
	mu        sync.Mutex
	seen      map[string]time.Time
	skew      time.Duration
	lastClean time.Time
	ops       int
}

func NewReplayGuard(skew time.Duration) *ReplayGuard {
	if skew <= 0 {
		skew = MaxReplaySkew
	}
	return &ReplayGuard{
		seen: make(map[string]time.Time),
		skew: skew,
	}
}

func (g *ReplayGuard) Check(msgID string, tsMs int64, now time.Time) error {
	msgTime := time.UnixMilli(tsMs)
	diff := now.Sub(msgTime)
	if diff < 0 {
		diff = -diff
	}
	if diff > g.skew {
		return ErrReplayOrExpired
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	cutoff := now.Add(-g.skew)
	g.ops++
	if g.ops >= 64 || g.lastClean.IsZero() || now.Sub(g.lastClean) >= 10*time.Second {
		for id, seenAt := range g.seen {
			if seenAt.Before(cutoff) {
				delete(g.seen, id)
			}
		}
		g.lastClean = now
		g.ops = 0
	}
	if seenAt, exists := g.seen[msgID]; exists {
		if !seenAt.Before(cutoff) {
			return ErrReplayOrExpired
		}
		delete(g.seen, msgID)
	}
	g.seen[msgID] = now
	return nil
}
