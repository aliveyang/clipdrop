package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"clipdrop/desktop/internal/clipboard"
	"clipdrop/desktop/internal/config"
	"clipdrop/desktop/internal/protocol"
	"clipdrop/desktop/internal/transfer"
)

func makeLANTestClient(t *testing.T, name string, baseCfg *config.Config) (*Client, *config.Config, *clipboard.NoopWriter) {
	t.Helper()
	var cfg config.Config
	if baseCfg == nil {
		c, err := config.NewDefault(name, "http://127.0.0.1:1", t.TempDir())
		if err != nil {
			t.Fatalf("NewDefault: %v", err)
		}
		cfg = *c
	} else {
		cfg = *baseCfg
		cfg.Device.DeviceID = "dev-" + name
		cfg.Device.Name = name
		cfg.Receive.DownloadDir = t.TempDir()
	}
	xfer, err := transfer.NewManager(cfg.Receive.DownloadDir, 1, 10)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(xfer.Close)
	clip := &clipboard.NoopWriter{}
	cli, err := New(&cfg, clip, xfer)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	t.Cleanup(cli.Close)
	return cli, &cfg, clip
}

func TestLANAuthRejectsMissingOrWrongToken(t *testing.T) {
	receiver, _, _ := makeLANTestClient(t, "recv", nil)
	addr, err := receiver.StartLANServer("127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartLANServer: %v", err)
	}
	defer receiver.StopLANServer()

	base := "http://" + addr
	for _, tc := range []struct {
		name   string
		method string
		path   string
		token  string
	}{
		{"ping no token", http.MethodGet, "/api/lan/ping", ""},
		{"ping wrong token", http.MethodGet, "/api/lan/ping", "wrong_token_0123456789abcdef"},
		{"send no token", http.MethodPost, "/api/lan/send", ""},
		{"send wrong token", http.MethodPost, "/api/lan/send", "wrong_token_0123456789abcdef"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(tc.method, base+tc.path, bytes.NewReader([]byte("{}")))
			if tc.token != "" {
				req.Header.Set("X-PC-Auth-Token", tc.token)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("expected 403, got %d", resp.StatusCode)
			}
		})
	}
}

func TestLANDirectTextAndBinaryChunkDelivery(t *testing.T) {
	var relayHits atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relayHits.Add(1)
		http.Error(w, "should not hit relay", http.StatusInternalServerError)
	}))
	defer relay.Close()

	sender, senderCfg, _ := makeLANTestClient(t, "sender", nil)
	senderCfg.Transport.CustomRelayURL = relay.URL
	senderCfg.Transport.RelayMode = "custom"
	_ = sender.ApplyConfig(senderCfg, false)

	receiver, recvCfg, recvClip := makeLANTestClient(t, "recv", senderCfg)
	addr, err := receiver.StartLANServer("127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartLANServer: %v", err)
	}
	defer receiver.StopLANServer()

	sender.SetLANPeerEndpoint(recvCfg.Device.DeviceID, "http://"+addr)

	// 1. Direct LAN text delivery
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := sender.SendText(ctx, "hello over LAN", recvCfg.Device.DeviceID)
	if err != nil {
		t.Fatalf("SendText LAN failed: %v", err)
	}
	if res.Delivered != 1 {
		t.Fatalf("expected delivered=1, got %d", res.Delivered)
	}
	if got, _ := recvClip.ReadText(); got != "hello over LAN" {
		t.Fatalf("unexpected receiver clipboard: %q", got)
	}

	// 2. Direct LAN binary file chunk delivery
	payload := []byte("binary chunk payload over direct LAN HTTP!")
	sum := sha256.Sum256(payload)
	fileID := "lanfile-0001"
	nowMs := time.Now().UnixMilli()

	// Seed receiver incoming offer + register meta
	receiver.handleIncomingOffer(&protocol.Envelope{DeviceID: senderCfg.Device.DeviceID}, protocol.PlaintextFileOffer{
		FileID:         fileID,
		Name:           "lan-test.txt",
		Mime:           "text/plain",
		Size:           int64(len(payload)),
		ChunkSize:      len(payload),
		TotalChunks:    1,
		SHA256:         hex.EncodeToString(sum[:]),
		SenderDeviceID: senderCfg.Device.DeviceID,
		SenderName:     "sender",
		CreatedTs:      nowMs,
		ExpiresAt:      nowMs + 60_000,
	})
	receiver.mu.Lock()
	receiver.incomingOffers[fileID].Status = OfferReceiving
	receiver.mu.Unlock()
	if err := receiver.xfer.RegisterMeta(protocol.PlaintextFileMeta{
		FileID:      fileID,
		Name:        "lan-test.txt",
		Mime:        "text/plain",
		Size:        int64(len(payload)),
		ChunkSize:   len(payload),
		TotalChunks: 1,
		SHA256:      hex.EncodeToString(sum[:]),
		CreatedTs:   nowMs,
	}); err != nil {
		t.Fatalf("RegisterMeta: %v", err)
	}

	key, _ := senderCfg.KeyBytes()
	msgID := "lanchunk-001"
	aad := protocol.MakeAAD(senderCfg.Pairing.RoomID, "file-chunk", msgID, fileID, 0, nowMs)
	iv, ct, err := protocol.EncryptGCM(key, payload, aad)
	if err != nil {
		t.Fatalf("EncryptGCM: %v", err)
	}
	chunkRes, err := sender.postBinaryChunk(
		ctx,
		relay.URL,
		senderCfg.Pairing.PCAuthToken,
		senderCfg.Pairing.RoomID,
		senderCfg.Device.DeviceID,
		recvCfg.Device.DeviceID,
		msgID,
		fileID,
		0,
		1,
		nowMs,
		iv,
		ct,
	)
	if err != nil {
		t.Fatalf("postBinaryChunk LAN failed: %v", err)
	}
	if chunkRes.Delivered != 1 {
		t.Fatalf("expected chunk delivered=1, got %d", chunkRes.Delivered)
	}
	saved, err := os.ReadFile(filepath.Join(recvCfg.Receive.DownloadDir, "lan-test.txt"))
	if err != nil {
		t.Fatalf("expected saved file on receiver: %v", err)
	}
	if !bytes.Equal(saved, payload) {
		t.Fatalf("saved file mismatch: got %q want %q", saved, payload)
	}
	if relayHits.Load() != 0 {
		t.Fatalf("expected 0 relay hits on direct LAN delivery, got %d", relayHits.Load())
	}
}

func TestLANUnreachableFallsBackToRelay(t *testing.T) {
	var relayHits atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relayHits.Add(1)
		if r.Header.Get("X-PC-Auth-Token") == "" {
			http.Error(w, "missing token", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":           true,
			"msgId":        "relay-msg-1",
			"delivered":    1,
			"totalTargets": 1,
		})
	}))
	defer relay.Close()

	sender, senderCfg, _ := makeLANTestClient(t, "sender", nil)
	senderCfg.Transport.CustomRelayURL = relay.URL
	senderCfg.Transport.RelayMode = "custom"
	_ = sender.ApplyConfig(senderCfg, false)

	// Point to an unreachable loopback port
	sender.SetLANPeerEndpoint("dev-offline-peer", "http://127.0.0.1:1")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := sender.SendText(ctx, "fallback test", "dev-offline-peer")
	if err != nil {
		t.Fatalf("expected seamless relay fallback, got error: %v", err)
	}
	if res.Delivered != 1 {
		t.Fatalf("expected delivered=1 from relay, got %d", res.Delivered)
	}
	if relayHits.Load() != 1 {
		t.Fatalf("expected 1 relay hit, got %d", relayHits.Load())
	}
}

func TestLANPayloadTooLargeReturns413(t *testing.T) {
	receiver, recvCfg, _ := makeLANTestClient(t, "recv413", nil)
	addr, err := receiver.StartLANServer("127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartLANServer: %v", err)
	}
	defer receiver.StopLANServer()

	oversized := bytes.Repeat([]byte("a"), lanMaxTextBytes+1)
	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/api/lan/send", bytes.NewReader(oversized))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-PC-Auth-Token", recvCfg.Pairing.PCAuthToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d", resp.StatusCode)
	}
}

func TestLAN4xxDoesNotFallbackToRelay(t *testing.T) {
	var relayHits atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relayHits.Add(1)
		http.Error(w, "unexpected relay fallback", http.StatusInternalServerError)
	}))
	defer relay.Close()

	lanSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/lan/ping" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"ok":false,"code":"RATE_LIMITED"}`))
	}))
	defer lanSrv.Close()

	sender, senderCfg, _ := makeLANTestClient(t, "sender4xx", nil)
	senderCfg.Transport.CustomRelayURL = relay.URL
	senderCfg.Transport.RelayMode = "custom"
	_ = sender.ApplyConfig(senderCfg, false)
	sender.SetLANPeerEndpoint("dev-peer-429", lanSrv.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := sender.SendText(ctx, "rate limit test", "dev-peer-429")
	if err == nil {
		t.Fatal("expected RateLimitError from LAN peer, got nil")
	}
	if relayHits.Load() != 0 {
		t.Fatalf("expected 0 relay hits on 429 from LAN peer, got %d", relayHits.Load())
	}
}

func TestParseRetryAfter(t *testing.T) {
	if got := parseRetryAfter(""); got != time.Second {
		t.Fatalf("empty: got %v want 1s", got)
	}
	if got := parseRetryAfter("5"); got != 5*time.Second {
		t.Fatalf("5s: got %v want 5s", got)
	}
	if got := parseRetryAfter("120"); got != 30*time.Second {
		t.Fatalf("cap 120: got %v want 30s", got)
	}
	if got := parseRetryAfter("invalid"); got != time.Second {
		t.Fatalf("invalid: got %v want 1s", got)
	}
}
