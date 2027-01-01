package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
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
	Status         string `json:"status"` // pending, accepting, receiving, done, expired, cancelled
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
	lanSrv         *http.Server
	lanAddr        string
	reconnect      chan struct{}
	status         string
	dnd            bool
	lockBuf        []string
	history        []HistoryItem
	diagRing       []string
	incomingOffers map[string]*IncomingOffer
	outgoingOffers map[string]*outgoingOfferState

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
	relayURL, roomID, _, _, token, _, _ := c.snapshotAuth()
	endpoint := fmt.Sprintf("%s/api/room/status?roomId=%s", relayURL, url.QueryEscape(roomID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-PC-Auth-Token", token)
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

// SendText encrypts and sends text to other online devices in the same room (excluding self).
func (c *Client) SendText(ctx context.Context, text string, targetDeviceID string) (*SendResult, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("发送内容不能为空")
	}
	ts := time.Now().UnixMilli()
	res, msgID, _, err := c.sendEncryptedEnvelope(ctx, "text", "", targetDeviceID, protocol.PlaintextText{
		Text:      text,
		Format:    "plain",
		CreatedTs: ts,
	})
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

func (c *Client) Close() {
	c.StopLANServer()
	c.abortAllActiveOutgoingOnDisconnect()
	c.abortAllActiveIncomingOnDisconnect()
}

func (c *Client) recordHistory(item HistoryItem) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maxItems := c.cfg.Receive.HistoryMaxItems
	if maxItems <= 0 {
		return
	}
	c.history = append([]HistoryItem{item}, c.history...)
	if len(c.history) > maxItems {
		c.history = c.history[:maxItems]
	}
}

func (c *Client) recordDiag(msg string) {
	entry := fmt.Sprintf("%s %s", time.Now().Format(time.RFC3339), msg)
	c.mu.Lock()
	c.diagRing = append(c.diagRing, entry)
	if len(c.diagRing) > 30 {
		c.diagRing = c.diagRing[len(c.diagRing)-30:]
	}
	c.mu.Unlock()
}

// Diagnostics returns a sanitized runtime snapshot with zero secrets, keys, or auth tokens.
func (c *Client) Diagnostics() map[string]any {
	locked := c.clip.IsLocked()
	c.mu.RLock()
	events := append([]string(nil), c.diagRing...)
	snap := map[string]any{
		"deviceName":     c.cfg.Device.Name,
		"status":         c.status,
		"dnd":            c.dnd,
		"locked":         locked,
		"transportMode":  c.cfg.Transport.Mode,
		"relayMode":      c.cfg.Transport.RelayMode,
		"lanEnabled":     c.lanAddr != "",
		"lockBufLen":     len(c.lockBuf),
		"activeIncoming": len(c.incomingOffers),
		"activeOutgoing": len(c.outgoingOffers),
		"recentEvents":   events,
	}
	c.mu.RUnlock()
	return snap
}

func (c *Client) flushLockQueueIfUnlocked() {
	locked := c.clip.IsLocked()
	c.mu.RLock()
	curStatus := c.status
	c.mu.RUnlock()
	if locked {
		if curStatus == "online" {
			c.sendStatusFrame("locked")
			c.setStatus("locked")
			c.recordDiag("session locked")
		}
		return
	}
	if curStatus == "locked" {
		c.sendStatusFrame("online")
		c.setStatus("online")
		c.recordDiag("session unlocked")
	}
	c.mu.Lock()
	pending := c.lockBuf
	c.lockBuf = nil
	c.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	text := strings.Join(pending, "\n")
	if err := c.clip.WriteText(text); err != nil {
		log.Printf("FLUSH_LOCK_QUEUE_ERROR: %v", err)
		c.recordDiag(fmt.Sprintf("flush lock queue error: %v", err))
	} else {
		c.recordDiag(fmt.Sprintf("flushed %d buffered text item(s)", len(pending)))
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
