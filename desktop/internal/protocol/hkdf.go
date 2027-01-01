package protocol

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
)

const (
	// HKDFInfoPrefix scopes derived subkeys to ClipDrop v2.
	// Note: v1 remains active on the wire by default until explicit cutover.
	HKDFInfoPrefix = "clipdrop-v2|"

	SubkeyText  = "text"
	SubkeyChunk = "chunk"
	SubkeyLAN   = "lan"
	SubkeyAuth  = "auth"

	SubkeyLengthBytes = 32
)

// RoomSubkeys holds domain-separated 256-bit subkeys derived from a v2 master room key.
type RoomSubkeys struct {
	Text  []byte
	Chunk []byte
	LAN   []byte
	Auth  []byte
}

// DeriveHKDFSHA256 implements RFC 5869 HKDF-SHA256 without external dependencies.
func DeriveHKDFSHA256(ikm, salt, info []byte, length int) ([]byte, error) {
	if len(ikm) == 0 {
		return nil, errors.New("hkdf: empty input key material")
	}
	if length <= 0 || length > 255*sha256.Size {
		return nil, fmt.Errorf("hkdf: invalid output length %d", length)
	}
	if len(salt) == 0 {
		salt = make([]byte, sha256.Size)
	}

	// Extract: PRK = HMAC-SHA256(salt, IKM)
	extractor := hmac.New(sha256.New, salt)
	extractor.Write(ikm)
	prk := extractor.Sum(nil)

	// Expand: T(i) = HMAC-SHA256(PRK, T(i-1) | info | byte(i))
	out := make([]byte, 0, length)
	var prev []byte
	for counter := byte(1); len(out) < length; counter++ {
		expander := hmac.New(sha256.New, prk)
		expander.Write(prev)
		expander.Write(info)
		expander.Write([]byte{counter})
		prev = expander.Sum(nil)
		out = append(out, prev...)
	}
	return out[:length], nil
}

// DeriveRoomSubkeys derives 32-byte domain-separated subkeys (text, chunk, lan, auth)
// from a 32-byte master key using roomID as the HKDF salt.
func DeriveRoomSubkeys(masterKey []byte, roomID string) (*RoomSubkeys, error) {
	if len(masterKey) != SubkeyLengthBytes {
		return nil, fmt.Errorf("hkdf: expected %d-byte master key, got %d", SubkeyLengthBytes, len(masterKey))
	}
	if roomID == "" {
		return nil, errors.New("hkdf: empty roomId")
	}
	salt := []byte(roomID)
	derive := func(purpose string) ([]byte, error) {
		return DeriveHKDFSHA256(masterKey, salt, []byte(HKDFInfoPrefix+purpose), SubkeyLengthBytes)
	}
	textKey, err := derive(SubkeyText)
	if err != nil {
		return nil, err
	}
	chunkKey, err := derive(SubkeyChunk)
	if err != nil {
		return nil, err
	}
	lanKey, err := derive(SubkeyLAN)
	if err != nil {
		return nil, err
	}
	authKey, err := derive(SubkeyAuth)
	if err != nil {
		return nil, err
	}
	return &RoomSubkeys{
		Text:  textKey,
		Chunk: chunkKey,
		LAN:   lanKey,
		Auth:  authKey,
	}, nil
}
