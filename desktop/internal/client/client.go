package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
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

type Client struct {
	cfg      *config.Config
	key      []byte
	clip     clipboard.Writer
	xfer     *transfer.Manager
	replay   *protocol.ReplayGuard
	httpCli  *http.Client
	mu       sync.Mutex
	lockBuf  []string
	history  []protocol.PlaintextText
	OnText   func(text string, createdTs int64)
	OnFile   func(path string, meta protocol.PlaintextFileMeta)
	OnStatus func(status string)
}

func New(cfg *config.Config, clip clipboard.Writer, xfer *transfer.Manager) (*Client, error) {
	key, err := cfg.KeyBytes()
	if err != nil {
		return nil, err
	}
	return &Client{
		cfg:     cfg,
		key:     key,
		clip:    clip,
		xfer:    xfer,
		replay:  protocol.NewReplayGuard(protocol.MaxReplaySkew),
		httpCli: &http.Client{Timeout: 10 * time.Second},
	}, nil
}

func (c *Client) RegisterRoom(ctx context.Context) error {
	payload := map[string]string{
		"roomId":   c.cfg.Pairing.RoomID,
		"deviceId": c.cfg.Device.DeviceID,
		"name":     c.cfg.Device.Name,
	}
	raw, _ := json.Marshal(payload)
	endpoint := c.cfg.ActiveRelayURL() + "/api/room/register"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-PC-Auth-Token", c.cfg.Pairing.PCAuthToken)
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
	raw, _ := json.Marshal(map[string]string{"roomId": c.cfg.Pairing.RoomID})
	endpoint := c.cfg.ActiveRelayURL() + "/api/room/revoke"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-PC-Auth-Token", c.cfg.Pairing.PCAuthToken)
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

func (c *Client) wsURL() string {
	base := c.cfg.ActiveRelayURL()
	base = strings.Replace(base, "https://", "wss://", 1)
	base = strings.Replace(base, "http://", "ws://", 1)
	q := url.Values{}
	q.Set("roomId", c.cfg.Pairing.RoomID)
	q.Set("deviceId", c.cfg.Device.DeviceID)
	q.Set("name", c.cfg.Device.Name)
	return base + "/ws/pc?" + q.Encode()
}

func (c *Client) Run(ctx context.Context) error {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := c.RegisterRoom(ctx); err != nil {
			if errors.Is(err, ErrUnauthorized) {
				return err
			}
			log.Printf("register error: %v (retry in %s)", err, backoff)
		} else {
			err = c.runSession(ctx)
			if errors.Is(err, ErrUnauthorized) {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				log.Printf("ws session ended: %v (retry in %s)", err, backoff)
			}
		}

		jitter := time.Duration(rand.Intn(400)) * time.Millisecond
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff + jitter):
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}

func (c *Client) runSession(ctx context.Context) error {
	hdr := http.Header{}
	hdr.Set("X-PC-Auth-Token", c.cfg.Pairing.PCAuthToken)
	ws, err := DialWS(c.wsURL(), hdr, 10*time.Second)
	if err != nil {
		return err
	}
	defer ws.Close()

	if c.OnStatus != nil {
		c.OnStatus("online")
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
		ticker := time.NewTicker(25 * time.Second)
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
					"roomId": c.cfg.Pairing.RoomID,
					"msgId":  "ping",
					"ts":     time.Now().UnixMilli(),
				})
				_ = ws.WriteText(ping)
			}
		}
	}()

	for {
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

func (c *Client) sendAck(ws *WSConn, msgID, status, code string) {
	ack := protocol.Envelope{
		V:        1,
		Type:     "ack",
		RoomID:   c.cfg.Pairing.RoomID,
		MsgID:    msgID,
		Ts:       time.Now().UnixMilli(),
		DeviceID: c.cfg.Device.DeviceID,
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
	if err := protocol.ValidateEnvelope(&env); err != nil {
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
	plain, err := protocol.DecryptGCM(c.key, iv, ct, aad)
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
		c.recordHistory(pt)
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
			c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		c.sendAck(ws, env.MsgID, "ok", "")
	}
}

func (c *Client) handleBinaryFrame(ws *WSConn, payload []byte) {
	env, ct, err := protocol.DecodeBinaryWSFrame(payload)
	if err != nil {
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
	plain, err := protocol.DecryptGCM(c.key, iv, ct, aad)
	if err != nil {
		log.Printf("DECRYPT_FAILED chunk fileId=%s idx=%d", env.FileID, env.ChunkIndex)
		c.sendAck(ws, env.MsgID, "error", "DECRYPT_FAILED")
		return
	}
	done, finalPath, err := c.xfer.WriteChunk(env.FileID, env.ChunkIndex, plain)
	if err != nil {
		log.Printf("TRANSFER_ERROR fileId=%s idx=%d: %v", env.FileID, env.ChunkIndex, err)
		c.sendAck(ws, env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	if done {
		_ = c.clip.WriteText(finalPath)
		log.Printf("FILE_SAVED: %s", finalPath)
		if c.OnFile != nil {
			c.OnFile(finalPath, protocol.PlaintextFileMeta{FileID: env.FileID})
		}
	}
	c.sendAck(ws, env.MsgID, "ok", "")
}

func (c *Client) recordHistory(item protocol.PlaintextText) {
	maxItems := c.cfg.Receive.HistoryMaxItems
	if maxItems <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.history = append(c.history, item)
	if len(c.history) > maxItems {
		c.history = c.history[len(c.history)-maxItems:]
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
	for _, txt := range pending {
		_ = c.clip.WriteText(txt)
	}
}
