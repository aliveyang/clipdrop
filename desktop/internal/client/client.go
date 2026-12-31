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
	"sort"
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
	offerTTL       = 5 * time.Minute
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
	Kind     string `json:"kind,omitempty"`
	Status   string `json:"status"`
}

type IncomingOffer struct {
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
	Status         string `json:"status"` // pending, receiving, done, expired, cancelled
	ReceivedChunks int    `json:"receivedChunks"`
	FilePath       string `json:"filePath,omitempty"`
	Error          string `json:"error,omitempty"`
}

type OutgoingOffer struct {
	FileID          string `json:"fileId"`
	Name            string `json:"name"`
	Size            int64  `json:"size"`
	TargetDeviceID  string `json:"targetDeviceId,omitempty"`
	CreatedTs       int64  `json:"createdTs"`
	ExpiresAt       int64  `json:"expiresAt"`
	Status          string `json:"status"` // active, expired, cancelled
	ActiveTransfers int    `json:"activeTransfers"`
	CompletedCount  int    `json:"completedCount"`
}

type outgoingOfferState struct {
	meta            protocol.PlaintextFileOffer
	filePath        string
	ownedTempDir    string
	targetDeviceID  string
	cancelled       bool
	activeTransfers int
	completedCount  int
	cancelFuncs     map[string]context.CancelFunc
}

type SendResult struct {
	MsgID        string `json:"msgId"`
	Delivered    int    `json:"delivered"`
	TotalTargets int    `json:"totalTargets"`
	FileID       string `json:"fileId,omitempty"`
}

type Client struct {
	cfg     *config.Config
	key     []byte
	clip    clipboard.Writer
	xfer    *transfer.Manager
	replay  *protocol.ReplayGuard
	httpCli *http.Client

	mu             sync.RWMutex
	activeWS       *WSConn
	reconnect      chan struct{}
	status         string
	dnd            bool
	lockBuf        []string
	history        []HistoryItem
	incomingOffers map[string]*IncomingOffer
	outgoingOffers map[string]*outgoingOfferState
	acceptedFiles  map[string]bool

	OnText      func(text string, createdTs int64)
	OnFile      func(path string, meta protocol.PlaintextFileMeta)
	OnFileOffer func(offer IncomingOffer)
	OnStatus    func(status string)
}

func New(cfg *config.Config, clip clipboard.Writer, xfer *transfer.Manager) (*Client, error) {
	key, err := cfg.KeyBytes()
	if err != nil {
		return nil, err
	}
	c := &Client{
		cfg:            cfg,
		key:            key,
		clip:           clip,
		xfer:           xfer,
		replay:         protocol.NewReplayGuard(protocol.MaxReplaySkew),
		httpCli:        &http.Client{Timeout: 20 * time.Second},
		reconnect:      make(chan struct{}, 1),
		status:         "connecting",
		dnd:            cfg.Startup.DndPaused,
		incomingOffers: make(map[string]*IncomingOffer),
		outgoingOffers: make(map[string]*outgoingOfferState),
		acceptedFiles:  make(map[string]bool),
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

func (c *Client) snapshotAuth() (relayURL, roomID, deviceID, deviceName, token, pwaToken string, key []byte) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cfg.ActiveRelayURL(),
		c.cfg.Pairing.RoomID,
		c.cfg.Device.DeviceID,
		c.cfg.Device.Name,
		c.cfg.Pairing.PCAuthToken,
		c.cfg.Pairing.PWAAuthToken,
		append([]byte(nil), c.key...)
}

func (c *Client) RegisterRoom(ctx context.Context) error {
	relayURL, roomID, deviceID, deviceName, token, pwaToken, _ := c.snapshotAuth()
	payload := map[string]string{
		"roomId":       roomID,
		"deviceId":     deviceID,
		"name":         deviceName,
		"pwaAuthToken": pwaToken,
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
	relayURL, roomID, _, _, token, _, _ := c.snapshotAuth()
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
	relayURL, roomID, _, _, _, _, _ := c.snapshotAuth()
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
	relayURL, roomID, deviceID, _, _, _, key := c.snapshotAuth()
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

// OfferFile computes SHA-256 and broadcasts an encrypted file-offer envelope to peers.
// Actual file bytes are only streamed after a peer sends file-accept.
// If ownedTempDir is non-empty, its lifecycle is managed by Client and deleted once the offer
// expires/cancels and all active transfers finish.
func (c *Client) OfferFile(ctx context.Context, filePath string, targetDeviceID string, ownedTempDir string) (*SendResult, error) {
	f, err := os.Open(filePath)
	if err != nil {
		if ownedTempDir != "" {
			_ = os.RemoveAll(ownedTempDir)
		}
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		if ownedTempDir != "" {
			_ = os.RemoveAll(ownedTempDir)
		}
		return nil, err
	}
	if info.IsDir() {
		_ = f.Close()
		if ownedTempDir != "" {
			_ = os.RemoveAll(ownedTempDir)
		}
		return nil, errors.New("暂不支持直接发送文件夹")
	}
	if info.Size() > maxUploadBytes {
		_ = f.Close()
		if ownedTempDir != "" {
			_ = os.RemoveAll(ownedTempDir)
		}
		return nil, fmt.Errorf("文件超过上限 (%d MiB)", maxUploadBytes/(1024*1024))
	}

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		_ = f.Close()
		if ownedTempDir != "" {
			_ = os.RemoveAll(ownedTempDir)
		}
		return nil, err
	}
	_ = f.Close()
	fullSHA := hex.EncodeToString(h.Sum(nil))

	relayURL, roomID, deviceID, deviceName, _, _, key := c.snapshotAuth()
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

	nowMs := time.Now().UnixMilli()
	expiresAt := nowMs + int64(offerTTL/time.Millisecond)
	offer := protocol.PlaintextFileOffer{
		FileID:         fileID,
		Name:           info.Name(),
		Mime:           mimeType,
		Size:           info.Size(),
		ChunkSize:      chunkSize,
		TotalChunks:    totalChunks,
		SHA256:         fullSHA,
		SenderDeviceID: deviceID,
		SenderName:     deviceName,
		CreatedTs:      nowMs,
		ExpiresAt:      expiresAt,
	}

	st := &outgoingOfferState{
		meta:           offer,
		filePath:       filePath,
		ownedTempDir:   ownedTempDir,
		targetDeviceID: targetDeviceID,
		cancelFuncs:    make(map[string]context.CancelFunc),
	}
	c.mu.Lock()
	c.outgoingOffers[fileID] = st
	c.mu.Unlock()

	msgID := randomID(12)
	ptBytes, err := json.Marshal(offer)
	if err != nil {
		c.removeOutgoingAndCleanup(fileID)
		return nil, err
	}
	aad := protocol.MakeAAD(roomID, "file-offer", msgID, fileID, 0, nowMs)
	iv, ct, err := protocol.EncryptGCM(key, ptBytes, aad)
	if err != nil {
		c.removeOutgoingAndCleanup(fileID)
		return nil, err
	}
	env := protocol.Envelope{
		V:              protocol.Version,
		Type:           "file-offer",
		RoomID:         roomID,
		MsgID:          msgID,
		Ts:             nowMs,
		DeviceID:       deviceID,
		TargetDeviceID: targetDeviceID,
		FileID:         fileID,
		IV:             base64.RawURLEncoding.EncodeToString(iv),
		Ciphertext:     base64.RawURLEncoding.EncodeToString(ct),
	}
	res, err := c.postJSONEnvelope(ctx, relayURL, env)
	if err != nil {
		c.removeOutgoingAndCleanup(fileID)
		return nil, err
	}
	res.FileID = fileID
	c.recordHistory(HistoryItem{
		ID:        fileID,
		Direction: "out",
		Kind:      "file",
		Preview:   fmt.Sprintf("已发出文件通知：%s", info.Name()),
		FilePath:  filePath,
		FileName:  info.Name(),
		Timestamp: nowMs,
	})
	return res, nil
}

func (c *Client) removeOutgoingAndCleanup(fileID string) {
	c.mu.Lock()
	st := c.outgoingOffers[fileID]
	delete(c.outgoingOffers, fileID)
	var dirToRemove string
	if st != nil && st.ownedTempDir != "" {
		dirToRemove = st.ownedTempDir
		st.ownedTempDir = ""
	}
	c.mu.Unlock()
	if dirToRemove != "" {
		_ = os.RemoveAll(dirToRemove)
	}
}

func (c *Client) CancelOutgoingOffer(ctx context.Context, fileID string) error {
	c.mu.Lock()
	st, ok := c.outgoingOffers[fileID]
	if !ok {
		c.mu.Unlock()
		return errors.New("未找到该分享任务")
	}
	st.cancelled = true
	cancels := make([]context.CancelFunc, 0, len(st.cancelFuncs))
	for _, fn := range st.cancelFuncs {
		cancels = append(cancels, fn)
	}
	st.cancelFuncs = make(map[string]context.CancelFunc)
	var dirToRemove string
	if st.activeTransfers == 0 && st.ownedTempDir != "" {
		dirToRemove = st.ownedTempDir
		st.ownedTempDir = ""
	}
	c.mu.Unlock()

	for _, fn := range cancels {
		fn()
	}
	if dirToRemove != "" {
		_ = os.RemoveAll(dirToRemove)
	}

	// Best-effort broadcast file-cancel to peers
	relayURL, roomID, deviceID, _, _, _, key := c.snapshotAuth()
	msgID := randomID(12)
	ts := time.Now().UnixMilli()
	pt, _ := json.Marshal(protocol.PlaintextFileCancel{FileID: fileID, Reason: "cancelled"})
	aad := protocol.MakeAAD(roomID, "file-cancel", msgID, fileID, 0, ts)
	if iv, ct, err := protocol.EncryptGCM(key, pt, aad); err == nil {
		env := protocol.Envelope{
			V:              protocol.Version,
			Type:           "file-cancel",
			RoomID:         roomID,
			MsgID:          msgID,
			Ts:             ts,
			DeviceID:       deviceID,
			TargetDeviceID: st.targetDeviceID,
			FileID:         fileID,
			IV:             base64.RawURLEncoding.EncodeToString(iv),
			Ciphertext:     base64.RawURLEncoding.EncodeToString(ct),
		}
		_, _ = c.postJSONEnvelope(ctx, relayURL, env)
	}
	return nil
}

func (c *Client) IncomingOffers() []IncomingOffer {
	nowMs := time.Now().UnixMilli()
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]IncomingOffer, 0, len(c.incomingOffers))
	for _, o := range c.incomingOffers {
		if o.Status == "pending" && nowMs > o.ExpiresAt {
			o.Status = "expired"
		}
		out = append(out, *o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedTs > out[j].CreatedTs })
	return out
}

func (c *Client) OutgoingOffers() []OutgoingOffer {
	nowMs := time.Now().UnixMilli()
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]OutgoingOffer, 0, len(c.outgoingOffers))
	for _, st := range c.outgoingOffers {
		status := "active"
		if st.cancelled {
			status = "cancelled"
		} else if nowMs > st.meta.ExpiresAt {
			status = "expired"
		}
		out = append(out, OutgoingOffer{
			FileID:          st.meta.FileID,
			Name:            st.meta.Name,
			Size:            st.meta.Size,
			TargetDeviceID:  st.targetDeviceID,
			CreatedTs:       st.meta.CreatedTs,
			ExpiresAt:       st.meta.ExpiresAt,
			Status:          status,
			ActiveTransfers: st.activeTransfers,
			CompletedCount:  st.completedCount,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedTs > out[j].CreatedTs })
	return out
}

func (c *Client) AcceptIncomingOffer(ctx context.Context, fileID string) error {
	nowMs := time.Now().UnixMilli()
	c.mu.Lock()
	offer, ok := c.incomingOffers[fileID]
	if !ok {
		c.mu.Unlock()
		return errors.New("未找到该待接收文件")
	}
	if offer.Status == "cancelled" {
		c.mu.Unlock()
		return errors.New("发送端已取消该文件分享")
	}
	if offer.Status == "receiving" {
		c.mu.Unlock()
		return errors.New("文件正在接收中")
	}
	if offer.Status == "done" {
		c.mu.Unlock()
		return errors.New("该文件已接收完成")
	}
	if nowMs > offer.ExpiresAt {
		offer.Status = "expired"
		c.mu.Unlock()
		return errors.New("该文件分享已过期")
	}
	senderDeviceID := offer.SenderDeviceID
	offer.Status = "receiving"
	offer.ReceivedChunks = 0
	offer.Error = ""
	c.acceptedFiles[fileID] = true
	c.mu.Unlock()

	relayURL, roomID, deviceID, deviceName, _, _, key := c.snapshotAuth()
	msgID := randomID(12)
	ts := time.Now().UnixMilli()
	pt, err := json.Marshal(protocol.PlaintextFileAccept{
		FileID:           fileID,
		ReceiverDeviceID: deviceID,
		ReceiverName:     deviceName,
	})
	if err != nil {
		c.rollbackAccept(fileID, err.Error())
		return err
	}
	aad := protocol.MakeAAD(roomID, "file-accept", msgID, fileID, 0, ts)
	iv, ct, err := protocol.EncryptGCM(key, pt, aad)
	if err != nil {
		c.rollbackAccept(fileID, err.Error())
		return err
	}
	env := protocol.Envelope{
		V:              protocol.Version,
		Type:           "file-accept",
		RoomID:         roomID,
		MsgID:          msgID,
		Ts:             ts,
		DeviceID:       deviceID,
		TargetDeviceID: senderDeviceID,
		FileID:         fileID,
		IV:             base64.RawURLEncoding.EncodeToString(iv),
		Ciphertext:     base64.RawURLEncoding.EncodeToString(ct),
	}
	if _, err := c.postJSONEnvelope(ctx, relayURL, env); err != nil {
		c.rollbackAccept(fileID, err.Error())
		return err
	}
	return nil
}

func (c *Client) rollbackAccept(fileID, reason string) {
	c.mu.Lock()
	delete(c.acceptedFiles, fileID)
	if offer, ok := c.incomingOffers[fileID]; ok && offer.Status == "receiving" {
		offer.Status = "pending"
		offer.Error = reason
	}
	c.mu.Unlock()
}

func (c *Client) DismissIncomingOffer(fileID string) {
	c.mu.Lock()
	delete(c.incomingOffers, fileID)
	delete(c.acceptedFiles, fileID)
	c.mu.Unlock()
	c.xfer.Abort(fileID)
}

func (c *Client) streamOfferToPeer(st *outgoingOfferState, receiverDeviceID string, transferKey string, tCtx context.Context, cancel context.CancelFunc) {
	c.mu.RLock()
	filePath := st.filePath
	meta := st.meta
	c.mu.RUnlock()

	defer func() {
		cancel()
		var dirToRemove string
		c.mu.Lock()
		delete(st.cancelFuncs, transferKey)
		st.activeTransfers--
		if (st.cancelled || time.Now().UnixMilli() > st.meta.ExpiresAt) && st.activeTransfers == 0 && st.ownedTempDir != "" {
			dirToRemove = st.ownedTempDir
			st.ownedTempDir = ""
		}
		c.mu.Unlock()
		if dirToRemove != "" {
			_ = os.RemoveAll(dirToRemove)
		}
	}()

	err := c.streamFileBytes(tCtx, filePath, meta, receiverDeviceID)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Printf("STREAM_OFFER_ERROR fileId=%s peer=%s: %v", meta.FileID, receiverDeviceID, err)
		}
		return
	}
	c.mu.Lock()
	st.completedCount++
	c.mu.Unlock()
}

func (c *Client) streamFileBytes(ctx context.Context, filePath string, meta protocol.PlaintextFileOffer, targetDeviceID string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	relayURL, roomID, deviceID, _, _, _, key := c.snapshotAuth()
	metaMsgID := randomID(12)
	metaTs := time.Now().UnixMilli()
	metaPlain, err := json.Marshal(protocol.PlaintextFileMeta{
		FileID:      meta.FileID,
		Name:        meta.Name,
		Mime:        meta.Mime,
		Size:        meta.Size,
		ChunkSize:   meta.ChunkSize,
		TotalChunks: meta.TotalChunks,
		SHA256:      meta.SHA256,
		CreatedTs:   meta.CreatedTs,
	})
	if err != nil {
		return err
	}
	metaAAD := protocol.MakeAAD(roomID, "file-meta", metaMsgID, meta.FileID, 0, metaTs)
	metaIV, metaCT, err := protocol.EncryptGCM(key, metaPlain, metaAAD)
	if err != nil {
		return err
	}
	metaEnv := protocol.Envelope{
		V:              protocol.Version,
		Type:           "file-meta",
		RoomID:         roomID,
		MsgID:          metaMsgID,
		Ts:             metaTs,
		DeviceID:       deviceID,
		TargetDeviceID: targetDeviceID,
		FileID:         meta.FileID,
		IV:             base64.RawURLEncoding.EncodeToString(metaIV),
		Ciphertext:     base64.RawURLEncoding.EncodeToString(metaCT),
	}
	if _, err := c.postJSONEnvelope(ctx, relayURL, metaEnv); err != nil {
		return err
	}

	buf := make([]byte, meta.ChunkSize)
	for idx := 0; idx < meta.TotalChunks; idx++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, readErr := io.ReadFull(f, buf)
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return readErr
		}
		chunkPlain := buf[:n]
		msgID := randomID(12)
		ts := time.Now().UnixMilli()
		aad := protocol.MakeAAD(roomID, "file-chunk", msgID, meta.FileID, idx, ts)
		iv, ct, err := protocol.EncryptGCM(key, chunkPlain, aad)
		if err != nil {
			return err
		}
		if _, err := c.postBinaryChunk(ctx, relayURL, roomID, deviceID, targetDeviceID, msgID, meta.FileID, idx, meta.TotalChunks, ts, iv, ct); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) abortAllActiveOutgoingOnDisconnect() {
	c.mu.Lock()
	var cancels []context.CancelFunc
	var dirs []string
	for _, st := range c.outgoingOffers {
		st.cancelled = true
		for _, fn := range st.cancelFuncs {
			cancels = append(cancels, fn)
		}
		st.cancelFuncs = make(map[string]context.CancelFunc)
		if st.activeTransfers == 0 && st.ownedTempDir != "" {
			dirs = append(dirs, st.ownedTempDir)
			st.ownedTempDir = ""
		}
	}
	c.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	for _, d := range dirs {
		_ = os.RemoveAll(d)
	}
}

func (c *Client) cleanupExpiredOffers() {
	nowMs := time.Now().UnixMilli()
	var dirs []string
	c.mu.Lock()
	for id, st := range c.outgoingOffers {
		if (st.cancelled || nowMs > st.meta.ExpiresAt) && st.activeTransfers == 0 {
			if st.ownedTempDir != "" {
				dirs = append(dirs, st.ownedTempDir)
				st.ownedTempDir = ""
			}
			// Drop old expired/cancelled offers after 15 minutes to keep UI clean
			if nowMs-st.meta.ExpiresAt > int64(15*time.Minute/time.Millisecond) {
				delete(c.outgoingOffers, id)
			}
		}
	}
	c.mu.Unlock()
	for _, d := range dirs {
		_ = os.RemoveAll(d)
	}
}

func (c *Client) abortAllActiveIncomingOnDisconnect() {
	var abortIDs []string
	c.mu.Lock()
	for id, o := range c.incomingOffers {
		if o.Status == "receiving" {
			o.Status = "cancelled"
			o.Error = "网络连接中断，传输已中止"
			delete(c.acceptedFiles, id)
			abortIDs = append(abortIDs, id)
		}
	}
	c.mu.Unlock()
	for _, id := range abortIDs {
		c.xfer.Abort(id)
	}
}

func (c *Client) Close() {
	c.abortAllActiveOutgoingOnDisconnect()
	c.abortAllActiveIncomingOnDisconnect()
}

// SendFile offers a local file to other online devices in the room (two-phase handshake).
func (c *Client) SendFile(ctx context.Context, filePath string, targetDeviceID string) (*SendResult, error) {
	return c.OfferFile(ctx, filePath, targetDeviceID, "")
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
	relayURL, roomID, deviceID, deviceName, _, _, _ := c.snapshotAuth()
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
	_, roomID, _, _, token, _, _ := c.snapshotAuth()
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
		c.abortAllActiveOutgoingOnDisconnect()
		c.abortAllActiveIncomingOnDisconnect()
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
				c.cleanupExpiredOffers()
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
	_, roomID, deviceID, _, _, _, _ := c.snapshotAuth()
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
	if env.Type == "peer-offline" {
		if env.DeviceID != "" {
			c.handlePeerOffline(env.DeviceID)
		}
		return
	}
	_, roomID, _, _, _, _, key := c.snapshotAuth()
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

	case "file-offer":
		var offer protocol.PlaintextFileOffer
		if err := json.Unmarshal(plain, &offer); err != nil || !protocol.IsValidFileID(offer.FileID) {
			c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		if offer.SenderDeviceID == "" {
			offer.SenderDeviceID = env.DeviceID
		}
		if offer.ExpiresAt <= 0 {
			offer.ExpiresAt = time.Now().Add(offerTTL).UnixMilli()
		}
		item := IncomingOffer{
			FileID:         offer.FileID,
			Name:           offer.Name,
			Mime:           offer.Mime,
			Size:           offer.Size,
			ChunkSize:      offer.ChunkSize,
			TotalChunks:    offer.TotalChunks,
			SHA256:         offer.SHA256,
			SenderDeviceID: offer.SenderDeviceID,
			SenderName:     offer.SenderName,
			CreatedTs:      offer.CreatedTs,
			ExpiresAt:      offer.ExpiresAt,
			Status:         "pending",
		}
		c.mu.Lock()
		c.incomingOffers[offer.FileID] = &item
		cb := c.OnFileOffer
		c.mu.Unlock()
		if cb != nil {
			cb(item)
		}
		c.sendAck(ws, env.MsgID, "ok", "")

	case "file-accept":
		var acc protocol.PlaintextFileAccept
		if err := json.Unmarshal(plain, &acc); err != nil || !protocol.IsValidFileID(acc.FileID) {
			c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		receiverID := acc.ReceiverDeviceID
		if receiverID == "" {
			receiverID = env.DeviceID
		}
		if receiverID == "" {
			c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		c.mu.Lock()
		st, ok := c.outgoingOffers[acc.FileID]
		if !ok || st.cancelled {
			c.mu.Unlock()
			c.sendAck(ws, env.MsgID, "error", "OFFER_CANCELLED")
			return
		}
		if time.Now().UnixMilli() > st.meta.ExpiresAt {
			c.mu.Unlock()
			c.sendAck(ws, env.MsgID, "error", "OFFER_EXPIRED")
			return
		}
		// Atomically reserve transfer slot under lock so cleanupExpiredOffers cannot remove ownedTempDir
		transferKey := receiverID + ":" + randomID(6)
		tCtx, cancel := context.WithCancel(context.Background())
		st.activeTransfers++
		st.cancelFuncs[transferKey] = cancel
		c.mu.Unlock()

		c.sendAck(ws, env.MsgID, "ok", "")
		go c.streamOfferToPeer(st, receiverID, transferKey, tCtx, cancel)

	case "file-cancel":
		var cancelMsg protocol.PlaintextFileCancel
		if err := json.Unmarshal(plain, &cancelMsg); err != nil || !protocol.IsValidFileID(cancelMsg.FileID) {
			c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		c.handleIncomingCancel(cancelMsg.FileID, "发送端已取消分享")
		c.sendAck(ws, env.MsgID, "ok", "")

	case "file-meta":
		var meta protocol.PlaintextFileMeta
		if err := json.Unmarshal(plain, &meta); err != nil {
			c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		c.mu.RLock()
		accepted := c.acceptedFiles[meta.FileID]
		c.mu.RUnlock()
		if !accepted {
			c.sendAck(ws, env.MsgID, "error", "NOT_ACCEPTED")
			return
		}
		if err := c.xfer.RegisterMeta(meta); err != nil {
			log.Printf("REGISTER_META_ERROR fileId=%s: %v", meta.FileID, err)
			c.handleIncomingCancel(meta.FileID, "文件元信息校验失败")
			c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		c.sendAck(ws, env.MsgID, "ok", "")

	case "file-chunk":
		c.processDecryptedChunk(ws, &env, plain)
	}
}

func (c *Client) handleIncomingCancel(fileID, reason string) {
	c.mu.Lock()
	delete(c.acceptedFiles, fileID)
	if o, ok := c.incomingOffers[fileID]; ok && o.Status != "done" {
		o.Status = "cancelled"
		o.Error = reason
	}
	c.mu.Unlock()
	c.xfer.Abort(fileID)
}

func (c *Client) handlePeerOffline(deviceID string) {
	var abortIDs []string
	c.mu.Lock()
	for id, o := range c.incomingOffers {
		if o.SenderDeviceID == deviceID && o.Status != "done" {
			o.Status = "cancelled"
			o.Error = "发送端已离线"
			delete(c.acceptedFiles, id)
			abortIDs = append(abortIDs, id)
		}
	}
	c.mu.Unlock()
	for _, id := range abortIDs {
		c.xfer.Abort(id)
	}
}

func (c *Client) handleBinaryFrame(ws *WSConn, payload []byte) {
	env, ct, err := protocol.DecodeBinaryWSFrame(payload)
	if err != nil {
		return
	}
	_, roomID, _, _, _, _, key := c.snapshotAuth()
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
	c.mu.RLock()
	accepted := c.acceptedFiles[env.FileID]
	c.mu.RUnlock()
	if !accepted {
		c.sendAck(ws, env.MsgID, "error", "NOT_ACCEPTED")
		return
	}
	done, finalPath, err := c.xfer.WriteChunk(env.FileID, env.ChunkIndex, plain)
	if err != nil {
		log.Printf("TRANSFER_ERROR fileId=%s idx=%d: %v", env.FileID, env.ChunkIndex, err)
		c.handleIncomingCancel(env.FileID, "文件校验或写入失败")
		c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	c.mu.Lock()
	if o, ok := c.incomingOffers[env.FileID]; ok {
		o.ReceivedChunks++
		if done {
			o.Status = "done"
			o.FilePath = finalPath
		}
	}
	if done {
		delete(c.acceptedFiles, env.FileID)
	}
	c.mu.Unlock()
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
