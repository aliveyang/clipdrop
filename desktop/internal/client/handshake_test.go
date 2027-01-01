package client

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"clipdrop/desktop/internal/clipboard"
	"clipdrop/desktop/internal/config"
	"clipdrop/desktop/internal/protocol"
	"clipdrop/desktop/internal/transfer"
)

func readClientWSFrame(r io.Reader) ([]byte, error) {
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return nil, err
	}
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7f)
	if length == 126 {
		ext := make([]byte, 2)
		if _, err := io.ReadFull(r, ext); err != nil {
			return nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext))
	} else if length == 127 {
		ext := make([]byte, 8)
		if _, err := io.ReadFull(r, ext); err != nil {
			return nil, err
		}
		length = binary.BigEndian.Uint64(ext)
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return nil, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return payload, nil
}

func makeTestWSPair(t *testing.T) (*WSConn, net.Conn) {
	t.Helper()
	c1, c2 := net.Pipe()
	return &WSConn{conn: c1, br: bufio.NewReader(c1)}, c2
}

func makeTestClient(t *testing.T) (*Client, *config.Config, string) {
	t.Helper()
	saveDir := t.TempDir()
	cfg, err := config.NewDefault("TestPC", "http://127.0.0.1:1", saveDir)
	if err != nil {
		t.Fatalf("NewDefault: %v", err)
	}
	xfer, err := transfer.NewManager(saveDir, 24, 200)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(xfer.Close)
	cli, err := New(cfg, &clipboard.NoopWriter{}, xfer)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	t.Cleanup(cli.Close)
	return cli, cfg, saveDir
}

func encryptTestEnvelope(t *testing.T, key []byte, envType, roomID, msgID, fileID string, plainObj any) []byte {
	t.Helper()
	pt, err := json.Marshal(plainObj)
	if err != nil {
		t.Fatalf("marshal plaintext: %v", err)
	}
	ts := time.Now().UnixMilli()
	aad := protocol.MakeAAD(roomID, envType, msgID, fileID, 0, ts)
	iv, ct, err := protocol.EncryptGCM(key, pt, aad)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	raw, err := json.Marshal(protocol.Envelope{
		V:          protocol.Version,
		Type:       envType,
		RoomID:     roomID,
		MsgID:      msgID,
		Ts:         ts,
		DeviceID:   "dev-sender-001",
		FileID:     fileID,
		IV:         base64.RawURLEncoding.EncodeToString(iv),
		Ciphertext: base64.RawURLEncoding.EncodeToString(ct),
	})
	if err != nil {
		t.Fatalf("marshal env: %v", err)
	}
	return raw
}

func TestUnacceptedFileMetaIsRejected(t *testing.T) {
	cli, cfg, saveDir := makeTestClient(t)
	key, _ := cfg.KeyBytes()

	// Directly inject file-meta without user accepting an offer -> must NOT create .part file
	payload := encryptTestEnvelope(t, key, "file-meta", cfg.Pairing.RoomID, "msg-meta-unacc", "file-unacc-001", protocol.PlaintextFileMeta{
		FileID:      "file-unacc-001",
		Name:        "sneaky.txt",
		Mime:        "text/plain",
		Size:        5,
		ChunkSize:   256,
		TotalChunks: 1,
		SHA256:      "",
		CreatedTs:   time.Now().UnixMilli(),
	})

	// Passing nil WSConn is safe only if sendAck handles nil; let's check: use a real pair or test state directly.
	// Since handleTextFrame calls sendAck(ws, ...), we use a loopback net.Pipe wrapped in WSConn.
	c1, c2 := makeTestWSPair(t)
	defer c1.Close()
	defer c2.Close()

	ackCh := make(chan protocol.Envelope, 1)
	go func() {
		data, err := readClientWSFrame(c2)
		if err == nil {
			var env protocol.Envelope
			_ = json.Unmarshal(data, &env)
			ackCh <- env
		}
	}()

	cli.handleTextFrame(c1, payload)
	select {
	case ack := <-ackCh:
		if ack.Status != "error" || ack.Code != "NOT_ACCEPTED" {
			t.Fatalf("expected NOT_ACCEPTED error ack, got status=%s code=%s", ack.Status, ack.Code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ack")
	}

	parts, _ := os.ReadDir(filepath.Join(saveDir, ".clipdrop-parts"))
	if len(parts) != 0 {
		t.Fatalf("expected no .part files written before accept, got %d", len(parts))
	}
}

func TestOfferAcceptAndCancelLifecycle(t *testing.T) {
	cli, cfg, saveDir := makeTestClient(t)
	key, _ := cfg.KeyBytes()
	c1, c2 := makeTestWSPair(t)
	defer c1.Close()
	defer c2.Close()

	acks := make(chan protocol.Envelope, 8)
	go func() {
		for {
			data, err := readClientWSFrame(c2)
			if err != nil {
				return
			}
			var env protocol.Envelope
			if json.Unmarshal(data, &env) == nil {
				acks <- env
			}
		}
	}()

	content := []byte("hello two-phase clipdrop!")
	sum := sha256.Sum256(content)
	shaHex := hex.EncodeToString(sum[:])

	var offerNotified bool
	cli.OnFileOffer = func(o IncomingOffer) {
		if o.FileID == "file-hand-0001" && o.Name == "note.txt" {
			offerNotified = true
		}
	}

	// 1. Receive file-offer -> stored as pending, NOT written to disk
	offerPayload := encryptTestEnvelope(t, key, "file-offer", cfg.Pairing.RoomID, "msg-offer-0001", "file-hand-0001", protocol.PlaintextFileOffer{
		FileID:         "file-hand-0001",
		Name:           "note.txt",
		Mime:           "text/plain",
		Size:           int64(len(content)),
		ChunkSize:      256,
		TotalChunks:    1,
		SHA256:         shaHex,
		SenderDeviceID: "dev-sender-001",
		SenderName:     "LinuxBox",
		CreatedTs:      time.Now().UnixMilli(),
		ExpiresAt:      time.Now().Add(5 * time.Minute).UnixMilli(),
	})
	cli.handleTextFrame(c1, offerPayload)
	ack1 := <-acks
	if ack1.Status != "ok" {
		t.Fatalf("expected ok ack for file-offer, got %+v", ack1)
	}
	if !offerNotified {
		t.Fatal("OnFileOffer callback was not invoked")
	}
	offers := cli.IncomingOffers()
	if len(offers) != 1 || offers[0].Status != "pending" {
		t.Fatalf("unexpected incoming offers: %+v", offers)
	}

	// 2. Simulate user accepting offer locally (Accepting state), then receiving file-meta + file-chunk
	cli.mu.Lock()
	cli.incomingOffers["file-hand-0001"].Status = OfferAccepting
	cli.mu.Unlock()

	metaPayload := encryptTestEnvelope(t, key, "file-meta", cfg.Pairing.RoomID, "msg-meta-0001", "file-hand-0001", protocol.PlaintextFileMeta{
		FileID:      "file-hand-0001",
		Name:        "note.txt",
		Mime:        "text/plain",
		Size:        int64(len(content)),
		ChunkSize:   256,
		TotalChunks: 1,
		SHA256:      shaHex,
		CreatedTs:   time.Now().UnixMilli(),
	})
	cli.handleTextFrame(c1, metaPayload)
	if ack2 := <-acks; ack2.Status != "ok" {
		t.Fatalf("expected ok ack for accepted file-meta, got %+v", ack2)
	}
	// Late rollbackAccept after file-meta transitioned state to OfferReceiving must be ignored.
	cli.rollbackAccept("file-hand-0001", "late network error")
	cli.mu.RLock()
	stAfterRollback := cli.incomingOffers["file-hand-0001"].Status
	cli.mu.RUnlock()
	if stAfterRollback != OfferReceiving {
		t.Fatalf("expected status to remain %s after late rollback, got %s", OfferReceiving, stAfterRollback)
	}

	// Send file-chunk as JSON envelope
	ts := time.Now().UnixMilli()
	aad := protocol.MakeAAD(cfg.Pairing.RoomID, "file-chunk", "msg-chunk-0001", "file-hand-0001", 0, ts)
	iv, ct, err := protocol.EncryptGCM(key, content, aad)
	if err != nil {
		t.Fatalf("encrypt chunk: %v", err)
	}
	chunkPayload, _ := json.Marshal(protocol.Envelope{
		V:           protocol.Version,
		Type:        "file-chunk",
		RoomID:      cfg.Pairing.RoomID,
		MsgID:       "msg-chunk-0001",
		Ts:          ts,
		DeviceID:    "dev-sender-001",
		FileID:      "file-hand-0001",
		ChunkIndex:  0,
		TotalChunks: 1,
		IV:          base64.RawURLEncoding.EncodeToString(iv),
		Ciphertext:  base64.RawURLEncoding.EncodeToString(ct),
	})
	cli.handleTextFrame(c1, chunkPayload)
	if ack3 := <-acks; ack3.Status != "ok" {
		t.Fatalf("expected ok ack for file-chunk, got %+v", ack3)
	}

	gotBytes, err := os.ReadFile(filepath.Join(saveDir, "note.txt"))
	if err != nil {
		t.Fatalf("expected note.txt saved to disk: %v", err)
	}
	if string(gotBytes) != string(content) {
		t.Fatalf("saved content mismatch: got %q", string(gotBytes))
	}

	// 3. Test peer-offline cancels pending incoming offer from that sender
	offer2Payload := encryptTestEnvelope(t, key, "file-offer", cfg.Pairing.RoomID, "msg-offer-0002", "file-hand-0002", protocol.PlaintextFileOffer{
		FileID:         "file-hand-0002",
		Name:           "big.iso",
		Mime:           "application/octet-stream",
		Size:           1024,
		ChunkSize:      256,
		TotalChunks:    4,
		SenderDeviceID: "dev-sender-001",
		SenderName:     "LinuxBox",
		CreatedTs:      time.Now().UnixMilli(),
		ExpiresAt:      time.Now().Add(5 * time.Minute).UnixMilli(),
	})
	cli.handleTextFrame(c1, offer2Payload)
	<-acks

	offlineFrame, _ := json.Marshal(protocol.Envelope{
		V:        protocol.Version,
		Type:     "peer-offline",
		RoomID:   cfg.Pairing.RoomID,
		MsgID:    "offline-001",
		DeviceID: "dev-sender-001",
		Ts:       time.Now().UnixMilli(),
	})
	cli.handleTextFrame(c1, offlineFrame)

	if err := cli.AcceptIncomingOffer(context.Background(), "file-hand-0002"); err == nil {
		t.Fatal("expected AcceptIncomingOffer to fail after peer-offline")
	}
}

func TestStreamOfferSendsFileCancelOnFailure(t *testing.T) {
	var (
		mu          sync.Mutex
		cancelEnvs  []protocol.Envelope
		chunkHitCnt int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/send" {
			http.NotFound(w, r)
			return
		}
		ct := r.Header.Get("Content-Type")
		if strings.Contains(ct, "application/octet-stream") {
			mu.Lock()
			chunkHitCnt++
			mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"ok":false,"code":"INTERNAL_ERROR"}`))
			return
		}
		var env protocol.Envelope
		if err := json.NewDecoder(r.Body).Decode(&env); err == nil && env.Type == "file-cancel" {
			mu.Lock()
			cancelEnvs = append(cancelEnvs, env)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"delivered":1,"totalTargets":1,"acks":[{"deviceId":"peer-rx-001","status":"ok"}]}`))
	}))
	defer srv.Close()

	saveDir := t.TempDir()
	cfg, err := config.NewDefault("TestPC", srv.URL, saveDir)
	if err != nil {
		t.Fatalf("NewDefault: %v", err)
	}
	xfer, err := transfer.NewManager(saveDir, 24, 200)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(xfer.Close)
	cli, err := New(cfg, &clipboard.NoopWriter{}, xfer)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	t.Cleanup(cli.Close)

	srcPath := filepath.Join(t.TempDir(), "fail.bin")
	payload := []byte("0123456789abcdef")
	if err := os.WriteFile(srcPath, payload, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	sum := sha256.Sum256(payload)
	nowMs := time.Now().UnixMilli()
	st := &outgoingOfferState{
		meta: protocol.PlaintextFileOffer{
			FileID:      "file-fail-001",
			Name:        "fail.bin",
			Mime:        "application/octet-stream",
			Size:        int64(len(payload)),
			ChunkSize:   len(payload),
			TotalChunks: 1,
			SHA256:      hex.EncodeToString(sum[:]),
			CreatedTs:   nowMs,
			ExpiresAt:   nowMs + int64(5*time.Minute/time.Millisecond),
		},
		filePath:        srcPath,
		targetDeviceID:  "peer-rx-001",
		activeTransfers: 1,
		cancelFuncs:     make(map[string]context.CancelFunc),
	}
	tCtx, cancel := context.WithCancel(context.Background())
	st.cancelFuncs["peer-rx-001"] = cancel

	cli.streamOfferToPeer(st, "peer-rx-001", "peer-rx-001", tCtx, cancel)

	mu.Lock()
	gotCancels := append([]protocol.Envelope(nil), cancelEnvs...)
	gotChunks := chunkHitCnt
	mu.Unlock()

	if gotChunks != chunkMaxRetries {
		t.Fatalf("expected %d chunk retries, got %d", chunkMaxRetries, gotChunks)
	}
	if len(gotCancels) != 1 {
		t.Fatalf("expected 1 file-cancel envelope on stream failure, got %d", len(gotCancels))
	}
	if gotCancels[0].FileID != "file-fail-001" || gotCancels[0].TargetDeviceID != "peer-rx-001" {
		t.Fatalf("unexpected file-cancel target: %+v", gotCancels[0])
	}
}

func TestStreamOfferSkipsReceivedChunksOnResume(t *testing.T) {
	var (
		mu       sync.Mutex
		sentIdxs []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/send" {
			http.NotFound(w, r)
			return
		}
		if strings.Contains(r.Header.Get("Content-Type"), "application/octet-stream") {
			mu.Lock()
			sentIdxs = append(sentIdxs, r.Header.Get("X-Chunk-Index"))
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"delivered":1,"totalTargets":1,"acks":[{"deviceId":"peer-rx-002","status":"ok"}]}`))
	}))
	defer srv.Close()

	saveDir := t.TempDir()
	cfg, err := config.NewDefault("TestPC", srv.URL, saveDir)
	if err != nil {
		t.Fatalf("NewDefault: %v", err)
	}
	xfer, err := transfer.NewManager(saveDir, 24, 200)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(xfer.Close)
	cli, err := New(cfg, &clipboard.NoopWriter{}, xfer)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	t.Cleanup(cli.Close)

	srcPath := filepath.Join(t.TempDir(), "resume.bin")
	payload := []byte("0123456789abcdefghijXYZ")
	if err := os.WriteFile(srcPath, payload, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	sum := sha256.Sum256(payload)
	nowMs := time.Now().UnixMilli()
	st := &outgoingOfferState{
		meta: protocol.PlaintextFileOffer{
			FileID:      "file-resume-snd",
			Name:        "resume.bin",
			Mime:        "application/octet-stream",
			Size:        int64(len(payload)),
			ChunkSize:   10,
			TotalChunks: 3,
			SHA256:      hex.EncodeToString(sum[:]),
			CreatedTs:   nowMs,
			ExpiresAt:   nowMs + int64(5*time.Minute/time.Millisecond),
		},
		filePath:        srcPath,
		targetDeviceID:  "peer-rx-002",
		activeTransfers: 1,
		cancelFuncs:     make(map[string]context.CancelFunc),
	}
	tCtx, cancel := context.WithCancel(context.Background())
	st.cancelFuncs["peer-rx-002"] = cancel

	cli.streamOfferToPeer(st, "peer-rx-002", "peer-rx-002", tCtx, cancel, []int{0, 2})

	mu.Lock()
	got := append([]string(nil), sentIdxs...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "1" {
		t.Fatalf("expected only chunk index 1 to be sent on resume, got %v", got)
	}
}
