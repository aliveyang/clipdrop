package protocol_test

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func repoPath(parts ...string) string {
	all := append([]string{"..", "..", ".."}, parts...)
	return filepath.Join(all...)
}

func makeAAD(roomId, msgType, msgId, fileId string, chunkIndex int, ts int64) string {
	return fmt.Sprintf("v1|%s|%s|%s|%s|%d|%d", roomId, msgType, msgId, fileId, chunkIndex, ts)
}

func decryptGCM(key, iv, ctTag []byte, aad string) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, iv, ctTag, []byte(aad))
}

type textVectorsFile struct {
	KeyBase64url      string `json:"keyBase64url"`
	WrongKeyBase64url string `json:"wrongKeyBase64url"`
	Positive          []struct {
		Name                string `json:"name"`
		RoomId              string `json:"roomId"`
		MsgType             string `json:"msgType"`
		MsgId               string `json:"msgId"`
		FileId              string `json:"fileId"`
		ChunkIndex          int    `json:"chunkIndex"`
		Ts                  int64  `json:"ts"`
		IvBase64url         string `json:"ivBase64url"`
		Aad                 string `json:"aad"`
		PlaintextJson       string `json:"plaintextJson"`
		CiphertextBase64url string `json:"ciphertextBase64url"`
	} `json:"positive"`
	Negative []struct {
		Name        string `json:"name"`
		Source      string `json:"source"`
		Mutate      string `json:"mutate"`
		UseWrongKey bool   `json:"useWrongKey"`
		Override    struct {
			MsgId  string `json:"msgId"`
			FileId string `json:"fileId"`
			Ts     int64  `json:"ts"`
		} `json:"override"`
	} `json:"negative"`
}

func TestTextAESGCMVectors(t *testing.T) {
	data, err := os.ReadFile(repoPath("protocol", "vectors", "text-aes-gcm.json"))
	if err != nil {
		t.Fatalf("read text vectors: %v", err)
	}
	var tv textVectorsFile
	if err := json.Unmarshal(data, &tv); err != nil {
		t.Fatalf("unmarshal text vectors: %v", err)
	}
	key, err := base64.RawURLEncoding.DecodeString(tv.KeyBase64url)
	if err != nil {
		t.Fatalf("decode key: %v", err)
	}
	wrongKey, err := base64.RawURLEncoding.DecodeString(tv.WrongKeyBase64url)
	if err != nil {
		t.Fatalf("decode wrong key: %v", err)
	}

	byName := make(map[string]int)
	for i, c := range tv.Positive {
		byName[c.Name] = i
		aad := makeAAD(c.RoomId, c.MsgType, c.MsgId, c.FileId, c.ChunkIndex, c.Ts)
		if aad != c.Aad {
			t.Fatalf("aad mismatch for %s: got %q want %q", c.Name, aad, c.Aad)
		}
		iv, err := base64.RawURLEncoding.DecodeString(c.IvBase64url)
		if err != nil {
			t.Fatalf("decode iv: %v", err)
		}
		ct, err := base64.RawURLEncoding.DecodeString(c.CiphertextBase64url)
		if err != nil {
			t.Fatalf("decode ciphertext: %v", err)
		}
		plain, err := decryptGCM(key, iv, ct, aad)
		if err != nil {
			t.Fatalf("positive decrypt failed for %s: %v", c.Name, err)
		}
		if string(plain) != c.PlaintextJson {
			t.Fatalf("plaintext mismatch for %s: got %q want %q", c.Name, string(plain), c.PlaintextJson)
		}
	}

	for _, n := range tv.Negative {
		base := tv.Positive[byName[n.Source]]
		iv, _ := base64.RawURLEncoding.DecodeString(base.IvBase64url)
		ct, _ := base64.RawURLEncoding.DecodeString(base.CiphertextBase64url)
		if n.Mutate == "flip_ciphertext_byte_0" {
			ct[0] ^= 0xff
		}
		msgId := base.MsgId
		if n.Override.MsgId != "" {
			msgId = n.Override.MsgId
		}
		fileId := base.FileId
		if n.Override.FileId != "" {
			fileId = n.Override.FileId
		}
		ts := base.Ts
		if n.Override.Ts != 0 {
			ts = n.Override.Ts
		}
		aad := makeAAD(base.RoomId, base.MsgType, msgId, fileId, base.ChunkIndex, ts)
		k := key
		if n.UseWrongKey {
			k = wrongKey
		}
		if _, err := decryptGCM(k, iv, ct, aad); err == nil {
			t.Fatalf("negative vector %s unexpectedly succeeded", n.Name)
		}
	}
}

type fileChunkVectorsFile struct {
	KeyBase64url       string `json:"keyBase64url"`
	RoomId             string `json:"roomId"`
	FileId             string `json:"fileId"`
	TotalSize          int64  `json:"totalSize"`
	ArrivalOrder       []int  `json:"arrivalOrder"`
	ExpectedFullSha256 string `json:"expectedFullSha256"`
	Chunks             []struct {
		ChunkIndex          int               `json:"chunkIndex"`
		Offset              int64             `json:"offset"`
		MsgId               string            `json:"msgId"`
		Ts                  int64             `json:"ts"`
		IvBase64url         string            `json:"ivBase64url"`
		Aad                 string            `json:"aad"`
		PlaintextBase64url  string            `json:"plaintextBase64url"`
		CiphertextBase64url string            `json:"ciphertextBase64url"`
		Headers             map[string]string `json:"headers"`
	} `json:"chunks"`
	Negative []struct {
		Name           string `json:"name"`
		ChunkIndex     int    `json:"chunkIndex"`
		OverrideFileId string `json:"overrideFileId"`
		TruncateBytes  int    `json:"truncateBytes"`
		FlipByte       *int   `json:"flipByte"`
	} `json:"negative"`
}

func TestFileChunkOutOfOrderWriteAt(t *testing.T) {
	data, err := os.ReadFile(repoPath("protocol", "vectors", "file-chunk-aes-gcm.json"))
	if err != nil {
		t.Fatalf("read file-chunk vectors: %v", err)
	}
	var fv fileChunkVectorsFile
	if err := json.Unmarshal(data, &fv); err != nil {
		t.Fatalf("unmarshal file-chunk vectors: %v", err)
	}
	key, err := base64.RawURLEncoding.DecodeString(fv.KeyBase64url)
	if err != nil {
		t.Fatalf("decode key: %v", err)
	}

	partFile := filepath.Join(t.TempDir(), "reassembled.part")
	f, err := os.OpenFile(partFile, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("create part file: %v", err)
	}
	defer f.Close()

	for _, idx := range fv.ArrivalOrder {
		ch := fv.Chunks[idx]
		aad := makeAAD(
			ch.Headers["X-Room-Id"],
			ch.Headers["X-Msg-Type"],
			ch.Headers["X-Msg-Id"],
			ch.Headers["X-File-Id"],
			ch.ChunkIndex,
			ch.Ts,
		)
		if aad != ch.Aad {
			t.Fatalf("chunk %d aad mismatch: %q != %q", idx, aad, ch.Aad)
		}
		iv, _ := base64.RawURLEncoding.DecodeString(ch.Headers["X-IV"])
		ct, _ := base64.RawURLEncoding.DecodeString(ch.CiphertextBase64url)
		plain, err := decryptGCM(key, iv, ct, aad)
		if err != nil {
			t.Fatalf("chunk %d decrypt failed: %v", idx, err)
		}
		if _, err := f.WriteAt(plain, ch.Offset); err != nil {
			t.Fatalf("WriteAt chunk %d offset %d: %v", idx, ch.Offset, err)
		}
	}

	// Compute SHA-256 only AFTER all chunks are assembled on disk
	assembled, err := os.ReadFile(partFile)
	if err != nil {
		t.Fatalf("read assembled file: %v", err)
	}
	if int64(len(assembled)) != fv.TotalSize {
		t.Fatalf("size mismatch: got %d want %d", len(assembled), fv.TotalSize)
	}
	sum := sha256.Sum256(assembled)
	if hex.EncodeToString(sum[:]) != fv.ExpectedFullSha256 {
		t.Fatalf("sha256 mismatch: got %s want %s", hex.EncodeToString(sum[:]), fv.ExpectedFullSha256)
	}

	for _, n := range fv.Negative {
		ch := fv.Chunks[n.ChunkIndex]
		iv, _ := base64.RawURLEncoding.DecodeString(ch.IvBase64url)
		ct, _ := base64.RawURLEncoding.DecodeString(ch.CiphertextBase64url)
		if n.TruncateBytes > 0 {
			ct = ct[:len(ct)-n.TruncateBytes]
		}
		if n.FlipByte != nil {
			ct[*n.FlipByte] ^= 0xff
		}
		fileId := fv.FileId
		if n.OverrideFileId != "" {
			fileId = n.OverrideFileId
		}
		aad := makeAAD(fv.RoomId, "file-chunk", ch.MsgId, fileId, ch.ChunkIndex, ch.Ts)
		if _, err := decryptGCM(key, iv, ct, aad); err == nil {
			t.Fatalf("negative chunk vector %s unexpectedly succeeded", n.Name)
		}
	}
}

var (
	reCtrlAndBidi   = regexp.MustCompile("[\x00-\x1f\x7f\u200e\u200f\u202a-\u202e\u2066-\u2069]")
	reWinIllegal    = regexp.MustCompile(`[<>:"/\\|?*]`)
	reWinReserved   = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9])(\..*)?$`)
	reTrailingDotSp = regexp.MustCompile(`[. ]+$`)
)

func sanitizeFilenameReference(input string, existing []string, maxLen int, fallback string) string {
	slashNorm := strings.ReplaceAll(input, `\`, `/`)
	name := path.Base(slashNorm)
	if name == "." || name == "/" {
		name = ""
	}
	// Minimal NFD->NFC note: production internal/storage/save.go will use golang.org/x/text/unicode/norm.NFC
	name = strings.ReplaceAll(name, "e\u0301", "\u00e9")
	name = reCtrlAndBidi.ReplaceAllString(name, "")
	name = reWinIllegal.ReplaceAllString(name, "_")
	name = strings.TrimSpace(name)
	name = reTrailingDotSp.ReplaceAllString(name, "")
	if name == "" {
		name = fallback
	}
	if reWinReserved.MatchString(name) {
		name = "_" + name
	}
	if utf8.RuneCountInString(name) > maxLen {
		ext := path.Ext(name)
		stem := strings.TrimSuffix(name, ext)
		allowed := maxLen - utf8.RuneCountInString(ext)
		if allowed < 1 {
			allowed = 1
		}
		runes := []rune(stem)
		name = string(runes[:allowed]) + ext
	}
	seen := make(map[string]bool, len(existing))
	for _, e := range existing {
		seen[e] = true
	}
	if !seen[name] {
		return name
	}
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; i < 10000; i++ {
		cand := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if !seen[cand] {
			return cand
		}
	}
	panic("unable to allocate unique filename")
}

func TestFilenameSanitizationVectors(t *testing.T) {
	data, err := os.ReadFile(repoPath("protocol", "vectors", "filename-sanitize.json"))
	if err != nil {
		t.Fatalf("read filename vectors: %v", err)
	}
	var fv struct {
		MaxFilenameLength int    `json:"maxFilenameLength"`
		FallbackName      string `json:"fallbackName"`
		Cases             []struct {
			Name           string   `json:"name"`
			Input          string   `json:"input"`
			Existing       []string `json:"existing"`
			Expected       *string  `json:"expected"`
			ExpectedMaxLen *int     `json:"expectedMaxLen"`
			ExpectedSuffix *string  `json:"expectedSuffix"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fv); err != nil {
		t.Fatalf("unmarshal filename vectors: %v", err)
	}
	for _, c := range fv.Cases {
		got := sanitizeFilenameReference(c.Input, c.Existing, fv.MaxFilenameLength, fv.FallbackName)
		if c.Expected != nil && got != *c.Expected {
			t.Fatalf("case %s: got %q want %q", c.Name, got, *c.Expected)
		}
		if c.ExpectedMaxLen != nil && utf8.RuneCountInString(got) > *c.ExpectedMaxLen {
			t.Fatalf("case %s: len %d > %d", c.Name, utf8.RuneCountInString(got), *c.ExpectedMaxLen)
		}
		if c.ExpectedSuffix != nil && !strings.HasSuffix(got, *c.ExpectedSuffix) {
			t.Fatalf("case %s: %q missing suffix %q", c.Name, got, *c.ExpectedSuffix)
		}
	}
}
