package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	mrand "math/rand"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"clipdrop/desktop/internal/clipboard"
	"clipdrop/desktop/internal/config"
	"clipdrop/desktop/internal/protocol"
	"clipdrop/desktop/internal/transfer"
)

const (
	pingInterval   = 25 * time.Second
	readTimeout    = 75 * time.Second
	maxUploadBytes = 200 * 1024 * 1024
)

type HistoryItem struct {
	ID        string `json:"id"`
	Direction string `json:"direction"` // "in" or "out"
	Kind      string `json:"kind"`      // "text" or "file"
	Preview   string `json:"preview"`
	Text      string `json:"text,omitempty"`
	FilePath  string `json:"filePath,omitempty"`
	FileName  string `json:"fileName,omitempty"`
	Timestamp int64  `json:"ts"`
}

type PeerDevice struct {
	DeviceID string `json:"deviceId"`
	Name     string `json:"name"`
	Status   string `json:"status"`
}

type SendResult struct {
	MsgID        string `json:"msgId"`
	Delivered    int    `json:"delivered"`
	TotalTargets int    `json:"totalTargets"`
}

type Client struct {
	cfg     *config.Config
	key     []byte
	clip    clipboard.Writer
	xfer    *transfer.Manager
	replay  *protocol.ReplayGuard
	httpCli *http.Client

	mu        sync.RWMutex
	activeWS  *WSConn
	reconnect chan struct{}
	status    string
	dnd       bool
	lockBuf   []string
	history   []HistoryItem

	OnText   func(text string, createdTs int64)
	OnFile   func(path string, meta protocol.PlaintextFileMeta)
	OnStatus func(status string)
}

func New(cfg *config.Config, clip clipboard.Writer, xfer *transfer.Manager) (*Client, error) {
	key, err := cfg.KeyBytes()
	if err != nil {
		return nil, err
	}
	c := &Client{
		cfg:       cfg,
		key:       key,
		clip:      clip,
		xfer:      xfer,
		replay:    protocol.NewReplayGuard(protocol.MaxReplaySkew),
		httpCli:   &http.Client{Timeout: 20 * time.Second},
		reconnect: make(chan struct{}, 1),
		status:    "connecting",
		dnd:       cfg.Startup.DndPaused,
	}
	clip.SetLockCallback(func(locked bool) {
		if locked {
			c.sendStatusFrame("locked")
		} else {
			c.sendStatusFrame("online")
			c.flushLockQueueIfUnlocked()
		}
	})
	return c, nil
}

func (c *Client) Config() config.Config {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return *c.cfg
}

func (c *Client) Status() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.status
}

func (c *Client) setStatus(s string) {
	c.mu.Lock()
	c.status = s
	cb := c.OnStatus
	c.mu.Unlock()
	if cb != nil {
		cb(s)
	}
}

func (c *Client) IsDND() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.dnd
}

func (c *Client) SetDND(paused bool) {
	c.mu.Lock()
	c.dnd = paused
	c.cfg.Startup.DndPaused = paused
	c.mu.Unlock()
}

func (c *Client) History() []HistoryItem {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]HistoryItem, len(c.history))
	copy(out, c.history)
	return out
}

func (c *Client) ClearHistory() {
	c.mu.Lock()
	c.history = nil
	c.mu.Unlock()
}

func (c *Client) CopyHistoryItem(id string) error {
	c.mu.RLock()
	var found *HistoryItem
	for i := range c.history {
		if c.history[i].ID == id {
			item := c.history[i]
			found = &item
			break
		}
	}
	fileAction := c.cfg.Receive.FileAction
	c.mu.RUnlock()
	if found == nil {
		return errors.New("history item not found")
	}
	if found.Kind == "file" && found.FilePath != "" {
		if fileAction == "clipboard_file" {
			return c.clip.WriteFiles([]string{found.FilePath})
		}
		return c.clip.WriteText(found.FilePath)
	}
	return c.clip.WriteText(found.Text)
}

// ApplyConfig safely updates the active config under mutex, optionally triggering a WebSocket reconnect.
func (c *Client) ApplyConfig(cfg *config.Config, reconnect bool) error {
	key, err := cfg.KeyBytes()
	if err != nil {
		return err
	}
	copied := *cfg
	c.mu.Lock()
	c.cfg = &copied
	c.key = key
	c.dnd = copied.Startup.DndPaused
	ws := c.activeWS
	c.mu.Unlock()

	if reconnect {
		if ws != nil {
			_ = ws.Close()
		}
		select {
		case c.reconnect <- struct{}{}:
		default:
		}
	}
	return nil
}

// ReloadConfig swaps the active config/key and triggers an immediate WebSocket reconnect.
func (c *Client) ReloadConfig(cfg *config.Config) error {
	return c.ApplyConfig(cfg, true)
}

func (c *Client) snapshotAuth() (relayURL, roomID, deviceID, deviceName, token string, key []byte) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cfg.ActiveRelayURL(),
		c.cfg.Pairing.RoomID,
		c.cfg.Device.DeviceID,
		c.cfg.Device.Name,
		c.cfg.Pairing.PCAuthToken,
		append([]byte(nil), c.key...)
}

func (c *Client) RegisterRoom(ctx context.Context) error {
	relayURL, roomID, deviceID, deviceName, token, _ := c.snapshotAuth()
	payload := map[string]string{
		"roomId":   roomID,
		"deviceId": deviceID,
		"name":     deviceName,
	}
	raw, _ := json.Marshal(payload)
	endpoint := relayURL + "/api/room/register"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-PC-Auth-Token", token)
	resp, err := c.httpCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		return ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("register failed HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

func (c *Client) RevokeRoom(ctx context.Context) error {
	relayURL, roomID, _, _, token, _ := c.snapshotAuth()
	raw, _ := json.Marshal(map[string]string{"roomId": roomID})
	endpoint := relayURL + "/api/room/revoke"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-PC-Auth-Token", token)
	resp, err := c.httpCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		return ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("revoke failed HTTP %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) FetchRoomStatus(ctx context.Context) ([]PeerDevice, error) {
	relayURL, roomID, _, _, _, _ := c.snapshotAuth()
	endpoint := fmt.Sprintf("%s/api/room/status?roomId=%s", relayURL, url.QueryEscape(roomID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("room status HTTP %d", resp.StatusCode)
	}
	var out struct {
		OK      bool         `json:"ok"`
		Devices []PeerDevice `json:"devices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out.Devices, nil
}

func randomID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func chooseChunkSize(fileSize int64) int {
	if fileSize <= 2*1024*1024 {
		return 256 * 1024
	}
	if fileSize <= 20*1024*1024 {
		return 512 * 1024
	}
	return 1024 * 1024
}

// SendText encrypts and sends text to other online devices in the same room (excluding self).
func (c *Client) SendText(ctx context.Context, text string, targetDeviceID string) (*SendResult, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("发送内容不能为空")
	}
	relayURL, roomID, deviceID, _, _, key := c.snapshotAuth()
	msgID := randomID(12)
	ts := time.Now().UnixMilli()

	ptBytes, err := json.Marshal(protocol.PlaintextText{
		Text:      text,
		Format:    "plain",
		CreatedTs: ts,
	})
	if err != nil {
		return nil, err
	}
	aad := protocol.MakeAAD(roomID, "text", msgID, "-", 0, ts)
	iv, ct, err := protocol.EncryptGCM(key, ptBytes, aad)
	if err != nil {
		return nil, err
	}

	env := protocol.Envelope{
		V:              protocol.Version,
		Type:           "text",
		RoomID:         roomID,
		MsgID:          msgID,
		Ts:             ts,
		DeviceID:       deviceID,
		TargetDeviceID: targetDeviceID,
		IV:             base64.RawURLEncoding.EncodeToString(iv),
		Ciphertext:     base64.RawURLEncoding.EncodeToString(ct),
	}
	res, err := c.postJSONEnvelope(ctx, relayURL, env)
	if err != nil {
		return nil, err
	}
	c.recordHistory(HistoryItem{
		ID:        msgID,
		Direction: "out",
		Kind:      "text",
		Preview:   summarizeText(text, 80),
		Text:      text,
		Timestamp: ts,
	})
	return res, nil
}

// SendClipboard reads the current OS clipboard text and sends it to peer devices.
func (c *Client) SendClipboard(ctx context.Context, targetDeviceID string) (*SendResult, error) {
	txt, err := c.clip.ReadText()
	if err != nil {
		return nil, err
	}
	return c.SendText(ctx, txt, targetDeviceID)
}

// SendFile encrypts and uploads a local file in chunks to other online devices in the room.
func (c *Client) SendFile(ctx context.Context, filePath string, targetDeviceID string) (*SendResult, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, errors.New("暂不支持直接发送文件夹")
	}
	if info.Size() > maxUploadBytes {
		return nil, fmt.Errorf("文件超过上限 (%d MiB)", maxUploadBytes/(1024*1024))
	}

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	fullSHA := hex.EncodeToString(h.Sum(nil))
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	relayURL, roomID, deviceID, _, _, key := c.snapshotAuth()
	fileID := randomID(12)
	chunkSize := chooseChunkSize(info.Size())
	totalChunks := 1
	if info.Size() > 0 {
		totalChunks = int((info.Size() + int64(chunkSize) - 1) / int64(chunkSize))
	}
	mimeType := mime.TypeByExtension(filepath.Ext(info.Name()))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	// 1. Send encrypted file-meta
	metaMsgID := randomID(12)
	metaTs := time.Now().UnixMilli()
	metaPlain, err := json.Marshal(protocol.PlaintextFileMeta{
		FileID:      fileID,
		Name:        info.Name(),
		Mime:        mimeType,
		Size:        info.Size(),
		ChunkSize:   chunkSize,
		TotalChunks: totalChunks,
		SHA256:      fullSHA,
		CreatedTs:   metaTs,
	})
	if err != nil {
		return nil, err
	}
	metaAAD := protocol.MakeAAD(roomID, "file-meta", metaMsgID, fileID, 0, metaTs)
	metaIV, metaCT, err := protocol.EncryptGCM(key, metaPlain, metaAAD)
	if err != nil {
		return nil, err
	}
	metaEnv := protocol.Envelope{
		V:              protocol.Version,
		Type:           "file-meta",
		RoomID:         roomID,
		MsgID:          metaMsgID,
		Ts:             metaTs,
		DeviceID:       deviceID,
		TargetDeviceID: targetDeviceID,
		FileID:         fileID,
		IV:             base64.RawURLEncoding.EncodeToString(metaIV),
		Ciphertext:     base64.RawURLEncoding.EncodeToString(metaCT),
	}
	lastRes, err := c.postJSONEnvelope(ctx, relayURL, metaEnv)
	if err != nil {
		return nil, err
	}

	// 2. Stream encrypted binary chunks
	buf := make([]byte, chunkSize)
	for idx := 0; idx < totalChunks; idx++ {
		n, readErr := io.ReadFull(f, buf)
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return nil, readErr
		}
		chunkPlain := buf[:n]
		msgID := randomID(12)
		ts := time.Now().UnixMilli()
		aad := protocol.MakeAAD(roomID, "file-chunk", msgID, fileID, idx, ts)
		iv, ct, err := protocol.EncryptGCM(key, chunkPlain, aad)
		if err != nil {
			return nil, err
		}
		res, err := c.postBinaryChunk(ctx, relayURL, roomID, deviceID, targetDeviceID, msgID, fileID, idx, totalChunks, ts, iv, ct)
		if err != nil {
			return nil, err
		}
		lastRes = res
	}

	c.recordHistory(HistoryItem{
		ID:        fileID,
		Direction: "out",
		Kind:      "file",
		Preview:   fmt.Sprintf("已发送文件：%s", info.Name()),
		FilePath:  filePath,
		FileName:  info.Name(),
		Timestamp: time.Now().UnixMilli(),
	})
	return lastRes, nil
}

func (c *Client) postJSONEnvelope(ctx context.Context, relayURL string, env protocol.Envelope) (*SendResult, error) {
	raw, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, relayURL+"/api/send", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.doSendRequest(req)
}

func (c *Client) postBinaryChunk(
	ctx context.Context,
	relayURL, roomID, deviceID, targetDeviceID, msgID, fileID string,
	chunkIndex, totalChunks int,
	ts int64,
	iv, ct []byte,
) (*SendResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, relayURL+"/api/send", bytes.NewReader(ct))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Envelope-Version", "1")
	req.Header.Set("X-Msg-Type", "file-chunk")
	req.Header.Set("X-Room-Id", roomID)
	req.Header.Set("X-Msg-Id", msgID)
	req.Header.Set("X-File-Id", fileID)
	req.Header.Set("X-Chunk-Index", strconv.Itoa(chunkIndex))
	req.Header.Set("X-Total-Chunks", strconv.Itoa(totalChunks))
	req.Header.Set("X-Ts", strconv.FormatInt(ts, 10))
	req.Header.Set("X-IV", base64.RawURLEncoding.EncodeToString(iv))
	if deviceID != "" {
		req.Header.Set("X-Device-Id", deviceID)
	}
	if targetDeviceID != "" {
		req.Header.Set("X-Target-Device-Id", targetDeviceID)
	}
	return c.doSendRequest(req)
}

func (c *Client) doSendRequest(req *http.Request) (*SendResult, error) {
	resp, err := c.httpCli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接到中继服务: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusConflict {
		return nil, errors.New("目标设备当前不在线")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("发送失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out SendResult
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	if out.Delivered == 0 {
		return &out, errors.New("对方设备未确认接收（可能已断线或超时）")
	}
	return &out, nil
}

func (c *Client) wsURL() string {
	relayURL, roomID, deviceID, deviceName, _, _ := c.snapshotAuth()
	base := strings.Replace(relayURL, "https://", "wss://", 1)
	base = strings.Replace(base, "http://", "ws://", 1)
	q := url.Values{}
	q.Set("roomId", roomID)
	q.Set("deviceId", deviceID)
	q.Set("name", deviceName)
	return base + "/ws/pc?" + q.Encode()
}

func (c *Client) Run(ctx context.Context) error {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.setStatus("connecting")
		if err := c.RegisterRoom(ctx); err != nil {
			if errors.Is(err, ErrUnauthorized) {
				c.setStatus("unauthorized")
				return err
			}
			log.Printf("register error: %v (retry in %s)", err, backoff)
			c.setStatus("offline")
		} else {
			startedAt := time.Now()
			err = c.runSession(ctx)
			if errors.Is(err, ErrUnauthorized) {
				c.setStatus("unauthorized")
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Reset backoff after a healthy session so reconnect is fast
			if time.Since(startedAt) >= 5*time.Second {
				backoff = time.Second
			}
			if err != nil {
				log.Printf("ws session ended: %v (retry in %s)", err, backoff)
			}
			c.setStatus("offline")
		}

		jitter := time.Duration(mrand.Intn(400)) * time.Millisecond
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.reconnect:
			backoff = time.Second
			continue
		case <-time.After(backoff + jitter):
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}

func (c *Client) runSession(ctx context.Context) error {
	_, roomID, _, _, token, _ := c.snapshotAuth()
	hdr := http.Header{}
	hdr.Set("X-PC-Auth-Token", token)
	ws, err := DialWS(c.wsURL(), hdr, 10*time.Second)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.activeWS = ws
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.activeWS == ws {
			c.activeWS = nil
		}
		c.mu.Unlock()
		_ = ws.Close()
	}()

	if c.clip.IsLocked() {
		c.sendStatusFrame("locked")
		c.setStatus("locked")
	} else {
		c.setStatus("online")
	}

	stopCh := make(chan struct{})
	defer close(stopCh)
	go func() {
		select {
		case <-ctx.Done():
			_ = ws.Close()
		case <-stopCh:
		}
	}()

	// 25s heartbeat ping loop + flush lock queue when unlocked
	go func() {
		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				c.flushLockQueueIfUnlocked()
				ping, _ := json.Marshal(map[string]any{
					"v":      1,
					"type":   "ping",
					"roomId": roomID,
					"msgId":  "ping",
					"ts":     time.Now().UnixMilli(),
				})
				if err := ws.WriteText(ping); err != nil {
					_ = ws.Close()
					return
				}
			}
		}
	}()

	for {
		_ = ws.SetReadDeadline(time.Now().Add(readTimeout))
		op, payload, err := ws.ReadMessage()
		if err != nil {
			return err
		}
		switch op {
		case wsOpText:
			c.handleTextFrame(ws, payload)
		case wsOpBinary:
			c.handleBinaryFrame(ws, payload)
		}
	}
}

func (c *Client) sendStatusFrame(status string) {
	c.mu.RLock()
	ws := c.activeWS
	roomID := c.cfg.Pairing.RoomID
	deviceID := c.cfg.Device.DeviceID
	c.mu.RUnlock()
	if ws == nil {
		return
	}
	frame, _ := json.Marshal(protocol.Envelope{
		V:        protocol.Version,
		Type:     "status",
		RoomID:   roomID,
		MsgID:    "status",
		Ts:       time.Now().UnixMilli(),
		DeviceID: deviceID,
		Status:   status,
	})
	_ = ws.WriteText(frame)
}

func (c *Client) sendAck(ws *WSConn, msgID, status, code string) {
	_, roomID, deviceID, _, _, _ := c.snapshotAuth()
	ack := protocol.Envelope{
		V:        1,
		Type:     "ack",
		RoomID:   roomID,
		MsgID:    msgID,
		Ts:       time.Now().UnixMilli(),
		DeviceID: deviceID,
		Status:   status,
		Code:     code,
	}
	raw, _ := json.Marshal(ack)
	_ = ws.WriteText(raw)
}

func (c *Client) handleTextFrame(ws *WSConn, payload []byte) {
	var env protocol.Envelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return
	}
	if env.Type == "pong" || env.Type == "status" {
		return
	}
	_, roomID, _, _, _, key := c.snapshotAuth()
	if err := protocol.ValidateEnvelope(&env); err != nil || env.RoomID != roomID {
		c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	if err := c.replay.Check(env.MsgID, env.Ts, time.Now()); err != nil {
		c.sendAck(ws, env.MsgID, "error", "REPLAY_OR_EXPIRED")
		return
	}

	iv, err := protocol.DecodeIV(env.IV)
	if err != nil {
		c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	ct, err := protocol.DecodeCiphertext(env.Ciphertext)
	if err != nil {
		c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	fileID := env.FileID
	if fileID == "" {
		fileID = "-"
	}
	aad := protocol.MakeAAD(env.RoomID, env.Type, env.MsgID, fileID, env.ChunkIndex, env.Ts)
	plain, err := protocol.DecryptGCM(key, iv, ct, aad)
	if err != nil {
		log.Printf("DECRYPT_FAILED msgId=%s type=%s", env.MsgID, env.Type)
		c.sendAck(ws, env.MsgID, "error", "DECRYPT_FAILED")
		return
	}

	switch env.Type {
	case "text":
		var pt protocol.PlaintextText
		if err := json.Unmarshal(plain, &pt); err != nil {
			c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		c.recordHistory(HistoryItem{
			ID:        env.MsgID,
			Direction: "in",
			Kind:      "text",
			Preview:   summarizeText(pt.Text, 80),
			Text:      pt.Text,
			Timestamp: pt.CreatedTs,
		})
		if c.IsDND() {
			c.sendAck(ws, env.MsgID, "ok", "")
			return
		}
		if c.clip.IsLocked() {
			c.mu.Lock()
			c.lockBuf = append(c.lockBuf, pt.Text)
			c.mu.Unlock()
			c.sendAck(ws, env.MsgID, "locked", "")
			return
		}
		if err := c.clip.WriteText(pt.Text); err != nil {
			log.Printf("CLIPBOARD_ERROR: %v", err)
			c.sendAck(ws, env.MsgID, "error", "CLIPBOARD_ERROR")
			return
		}
		if c.OnText != nil {
			c.OnText(pt.Text, pt.CreatedTs)
		}
		c.sendAck(ws, env.MsgID, "ok", "")

	case "file-meta":
		var meta protocol.PlaintextFileMeta
		if err := json.Unmarshal(plain, &meta); err != nil {
			c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		if err := c.xfer.RegisterMeta(meta); err != nil {
			log.Printf("REGISTER_META_ERROR fileId=%s: %v", meta.FileID, err)
			c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		c.sendAck(ws, env.MsgID, "ok", "")

	case "file-chunk":
		c.processDecryptedChunk(ws, &env, plain)
	}
}

func (c *Client) handleBinaryFrame(ws *WSConn, payload []byte) {
	env, ct, err := protocol.DecodeBinaryWSFrame(payload)
	if err != nil {
		return
	}
	_, roomID, _, _, _, key := c.snapshotAuth()
	if env.RoomID != roomID {
		c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	if err := c.replay.Check(env.MsgID, env.Ts, time.Now()); err != nil {
		c.sendAck(ws, env.MsgID, "error", "REPLAY_OR_EXPIRED")
		return
	}
	iv, err := protocol.DecodeIV(env.IV)
	if err != nil {
		c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	aad := protocol.MakeAAD(env.RoomID, env.Type, env.MsgID, env.FileID, env.ChunkIndex, env.Ts)
	plain, err := protocol.DecryptGCM(key, iv, ct, aad)
	if err != nil {
		log.Printf("DECRYPT_FAILED chunk fileId=%s idx=%d", env.FileID, env.ChunkIndex)
		c.sendAck(ws, env.MsgID, "error", "DECRYPT_FAILED")
		return
	}
	c.processDecryptedChunk(ws, env, plain)
}

func (c *Client) processDecryptedChunk(ws *WSConn, env *protocol.Envelope, plain []byte) {
	done, finalPath, err := c.xfer.WriteChunk(env.FileID, env.ChunkIndex, plain)
	if err != nil {
		log.Printf("TRANSFER_ERROR fileId=%s idx=%d: %v", env.FileID, env.ChunkIndex, err)
		c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	if done {
		fileName := filepath.Base(finalPath)
		c.recordHistory(HistoryItem{
			ID:        env.FileID,
			Direction: "in",
			Kind:      "file",
			Preview:   fmt.Sprintf("收到文件：%s", fileName),
			FilePath:  finalPath,
			FileName:  fileName,
			Timestamp: time.Now().UnixMilli(),
		})
		if !c.IsDND() {
			c.mu.RLock()
			fileAction := c.cfg.Receive.FileAction
			c.mu.RUnlock()
			if fileAction == "copy_path" {
				_ = c.clip.WriteText(finalPath)
			} else {
				if err := c.clip.WriteFiles([]string{finalPath}); err != nil {
					log.Printf("CLIPBOARD_FILE_FALLBACK: %v", err)
					_ = c.clip.WriteText(finalPath)
				}
			}
		}
		log.Printf("FILE_SAVED: %s", finalPath)
		if c.OnFile != nil {
			c.OnFile(finalPath, protocol.PlaintextFileMeta{FileID: env.FileID, Name: fileName})
		}
	}
	c.sendAck(ws, env.MsgID, "ok", "")
}

func (c *Client) recordHistory(item HistoryItem) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maxItems := c.cfg.Receive.HistoryMaxItems
	if maxItems <= 0 {
		return
	}
	// Prepend newest item first for direct UI rendering
	c.history = append([]HistoryItem{item}, c.history...)
	if len(c.history) > maxItems {
		c.history = c.history[:maxItems]
	}
}

func (c *Client) flushLockQueueIfUnlocked() {
	if c.clip.IsLocked() {
		return
	}
	c.mu.Lock()
	pending := c.lockBuf
	c.lockBuf = nil
	c.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	// Write the latest item (or joined items if multiple arrived while locked)
	text := strings.Join(pending, "\n")
	if err := c.clip.WriteText(text); err != nil {
		log.Printf("FLUSH_LOCK_QUEUE_ERROR: %v", err)
	}
}

func summarizeText(s string, maxRunes int) string {
	clean := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	r := []rune(clean)
	if len(r) <= maxRunes {
		return clean
	}
	return string(r[:maxRunes]) + "…"
}
