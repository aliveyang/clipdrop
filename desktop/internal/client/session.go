package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	mrand "math/rand"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"clipdrop/desktop/internal/protocol"
)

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
	if err := ws.WriteText(frame); err != nil {
		log.Printf("SEND_STATUS_ERROR status=%s: %v", status, err)
		c.recordDiag(fmt.Sprintf("send status error: %v", err))
	}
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
	if err := ws.WriteText(raw); err != nil {
		log.Printf("SEND_ACK_ERROR msgId=%s status=%s: %v", msgID, status, err)
		c.recordDiag(fmt.Sprintf("send ack error: %v", err))
	}
}

func (c *Client) handleTextFrame(ws *WSConn, payload []byte) {
	c.handleTextPayload(payload, ws, func(msgID, status, code string) {
		c.sendAck(ws, msgID, status, code)
	})
}

func (c *Client) handleTextPayload(payload []byte, ws *WSConn, ack func(msgID, status, code string)) {
	var env protocol.Envelope
	if err := json.Unmarshal(payload, &env); err != nil {
		ack("", "error", "INVALID_ENVELOPE")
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
		ack(env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	if err := c.replay.Check(env.MsgID, env.Ts, time.Now()); err != nil {
		ack(env.MsgID, "error", "REPLAY_OR_EXPIRED")
		return
	}

	iv, err := protocol.DecodeIV(env.IV)
	if err != nil {
		ack(env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	ct, err := protocol.DecodeCiphertext(env.Ciphertext)
	if err != nil {
		ack(env.MsgID, "error", "INVALID_ENVELOPE")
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
		ack(env.MsgID, "error", "DECRYPT_FAILED")
		return
	}

	switch env.Type {
	case "text":
		var pt protocol.PlaintextText
		if err := json.Unmarshal(plain, &pt); err != nil {
			ack(env.MsgID, "error", "INVALID_ENVELOPE")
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
			ack(env.MsgID, "ok", "")
			return
		}
		if c.clip.IsLocked() {
			c.mu.Lock()
			c.lockBuf = append(c.lockBuf, pt.Text)
			c.mu.Unlock()
			ack(env.MsgID, "locked", "")
			return
		}
		if err := c.clip.WriteText(pt.Text); err != nil {
			log.Printf("CLIPBOARD_ERROR: %v", err)
			ack(env.MsgID, "error", "CLIPBOARD_ERROR")
			return
		}
		if c.OnText != nil {
			c.OnText(pt.Text, pt.CreatedTs)
		}
		ack(env.MsgID, "ok", "")

	case "file-offer":
		var offer protocol.PlaintextFileOffer
		if err := json.Unmarshal(plain, &offer); err != nil || !protocol.IsValidFileID(offer.FileID) {
			ack(env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		c.handleIncomingOffer(&env, offer)
		ack(env.MsgID, "ok", "")

	case "file-accept":
		var acc protocol.PlaintextFileAccept
		if err := json.Unmarshal(plain, &acc); err != nil || !protocol.IsValidFileID(acc.FileID) {
			ack(env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		c.handleFileAcceptWithAck(ack, &env, acc)

	case "file-cancel":
		var cancelMsg protocol.PlaintextFileCancel
		if err := json.Unmarshal(plain, &cancelMsg); err != nil || !protocol.IsValidFileID(cancelMsg.FileID) {
			ack(env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		c.handleIncomingCancel(cancelMsg.FileID, "发送端已取消分享")
		ack(env.MsgID, "ok", "")

	case "file-meta":
		var meta protocol.PlaintextFileMeta
		if err := json.Unmarshal(plain, &meta); err != nil {
			ack(env.MsgID, "error", "INVALID_ENVELOPE")
			return
		}
		c.handleFileMetaWithAck(ack, &env, meta)

	case "file-chunk":
		c.processDecryptedChunkWithAck(ack, &env, plain)
	}
}

func (c *Client) handleBinaryFrame(ws *WSConn, payload []byte) {
	env, ct, err := protocol.DecodeBinaryWSFrame(payload)
	if err != nil {
		return
	}
	_, roomID, _, _, _, _, key := c.snapshotAuth()
	c.handleBinaryPayload(env, ct, roomID, key, func(msgID, status, code string) {
		c.sendAck(ws, msgID, status, code)
	})
}

func (c *Client) handleBinaryPayload(env *protocol.Envelope, ct []byte, roomID string, key []byte, ack func(msgID, status, code string)) {
	if env.RoomID != roomID {
		ack(env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	if err := c.replay.Check(env.MsgID, env.Ts, time.Now()); err != nil {
		ack(env.MsgID, "error", "REPLAY_OR_EXPIRED")
		return
	}
	iv, err := protocol.DecodeIV(env.IV)
	if err != nil {
		ack(env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	aad := protocol.MakeAAD(env.RoomID, env.Type, env.MsgID, env.FileID, env.ChunkIndex, env.Ts)
	plain, err := protocol.DecryptGCM(key, iv, ct, aad)
	if err != nil {
		log.Printf("DECRYPT_FAILED chunk fileId=%s idx=%d", env.FileID, env.ChunkIndex)
		ack(env.MsgID, "error", "DECRYPT_FAILED")
		return
	}
	c.processDecryptedChunkWithAck(ack, env, plain)
}

func (c *Client) processDecryptedChunk(ws *WSConn, env *protocol.Envelope, plain []byte) {
	c.processDecryptedChunkWithAck(func(msgID, status, code string) {
		c.sendAck(ws, msgID, status, code)
	}, env, plain)
}

func (c *Client) processDecryptedChunkWithAck(ack func(msgID, status, code string), env *protocol.Envelope, plain []byte) {
	c.mu.RLock()
	offer, ok := c.incomingOffers[env.FileID]
	accepted := ok && isAcceptableState(offer.Status)
	c.mu.RUnlock()
	if !accepted {
		ack(env.MsgID, "error", "NOT_ACCEPTED")
		return
	}
	done, finalPath, err := c.xfer.WriteChunk(env.FileID, env.ChunkIndex, plain)
	if err != nil {
		log.Printf("TRANSFER_ERROR fileId=%s idx=%d: %v", env.FileID, env.ChunkIndex, err)
		c.handleIncomingCancel(env.FileID, "文件校验或写入失败")
		ack(env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	gotCount := c.xfer.ReceivedCount(env.FileID)
	c.mu.Lock()
	if o, ok := c.incomingOffers[env.FileID]; ok {
		if done {
			o.ReceivedChunks = o.TotalChunks
			o.Status = OfferDone
			o.FilePath = finalPath
		} else {
			o.ReceivedChunks = gotCount
		}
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
		log.Printf("FILE_SAVED: %s", finalPath)
		// Acknowledge after file.Sync()/SHA-256/rename succeeds, before potentially slow clipboard helpers.
		ack(env.MsgID, "ok", "")

		c.mu.RLock()
		fileAction := c.cfg.Receive.FileAction
		dnd := c.dnd
		onFile := c.OnFile
		c.mu.RUnlock()
		meta := protocol.PlaintextFileMeta{FileID: env.FileID, Name: fileName}
		go func() {
			if !dnd {
				if fileAction == "copy_path" {
					if err := c.clip.WriteText(finalPath); err != nil {
						log.Printf("CLIPBOARD_ERROR: %v", err)
					}
				} else {
					if err := c.clip.WriteFiles([]string{finalPath}); err != nil {
						log.Printf("CLIPBOARD_FILE_FALLBACK: %v", err)
						if err2 := c.clip.WriteText(finalPath); err2 != nil {
							log.Printf("CLIPBOARD_ERROR: %v", err2)
						}
					}
				}
			}
			if onFile != nil {
				onFile(finalPath, meta)
			}
		}()
		return
	}
	ack(env.MsgID, "ok", "")
}
