package protocol_test

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"clipdrop/desktop/internal/protocol"
)

type hkdfVectorsFile struct {
	Version            int    `json:"version"`
	Algorithm          string `json:"algorithm"`
	InfoPrefix         string `json:"infoPrefix"`
	KeyLengthBytes     int    `json:"keyLengthBytes"`
	MasterKeyBase64url string `json:"masterKeyBase64url"`
	Cases              []struct {
		Name        string            `json:"name"`
		RoomID      string            `json:"roomId"`
		ExpectedHex map[string]string `json:"expectedHex"`
	} `json:"cases"`
}

func TestHKDFSubkeyVectors(t *testing.T) {
	data, err := os.ReadFile(repoPath("protocol", "vectors", "hkdf-subkeys.json"))
	if err != nil {
		t.Fatalf("read hkdf vectors: %v", err)
	}
	var hv hkdfVectorsFile
	if err := json.Unmarshal(data, &hv); err != nil {
		t.Fatalf("unmarshal hkdf vectors: %v", err)
	}
	if hv.InfoPrefix != protocol.HKDFInfoPrefix {
		t.Fatalf("infoPrefix mismatch: got %q want %q", hv.InfoPrefix, protocol.HKDFInfoPrefix)
	}
	master, err := base64.RawURLEncoding.DecodeString(hv.MasterKeyBase64url)
	if err != nil {
		t.Fatalf("decode master key: %v", err)
	}

	seen := make(map[string]string)
	for _, c := range hv.Cases {
		keys, err := protocol.DeriveRoomSubkeys(master, c.RoomID)
		if err != nil {
			t.Fatalf("case %s derive failed: %v", c.Name, err)
		}
		got := map[string]string{
			protocol.SubkeyText:  hex.EncodeToString(keys.Text),
			protocol.SubkeyChunk: hex.EncodeToString(keys.Chunk),
			protocol.SubkeyLAN:   hex.EncodeToString(keys.LAN),
			protocol.SubkeyAuth:  hex.EncodeToString(keys.Auth),
		}
		for purpose, wantHex := range c.ExpectedHex {
			if got[purpose] != wantHex {
				t.Fatalf("case %s purpose %s mismatch:\n  got:  %s\n  want: %s", c.Name, purpose, got[purpose], wantHex)
			}
			if prev, dup := seen[got[purpose]]; dup {
				t.Fatalf("domain separation violation: %s/%s collides with %s", c.Name, purpose, prev)
			}
			seen[got[purpose]] = c.Name + "/" + purpose
		}
	}

	if _, err := protocol.DeriveRoomSubkeys(master[:16], "AbCdEfGhIjKlMnOpQrStUv"); err == nil {
		t.Fatal("expected error for short master key")
	}
	if _, err := protocol.DeriveRoomSubkeys(master, ""); err == nil {
		t.Fatal("expected error for empty roomId")
	}
}
