package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"clipdrop/desktop/internal/protocol"
)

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

// sendEncryptedEnvelope marshals plaintext, computes canonical AAD, encrypts with AES-256-GCM,
// and posts the resulting JSON envelope to /api/send.
func (c *Client) sendEncryptedEnvelope(
	ctx context.Context,
	msgType, fileID, targetDeviceID string,
	plaintext any,
) (*SendResult, string, int64, error) {
	relayURL, roomID, deviceID, _, _, _, key := c.snapshotAuth()
	msgID := randomID(12)
	ts := time.Now().UnixMilli()

	ptBytes, err := json.Marshal(plaintext)
	if err != nil {
		return nil, "", 0, err
	}
	aadFileID := fileID
	if aadFileID == "" {
		aadFileID = "-"
	}
	aad := protocol.MakeAAD(roomID, msgType, msgID, aadFileID, 0, ts)
	iv, ct, err := protocol.EncryptGCM(key, ptBytes, aad)
	if err != nil {
		return nil, "", 0, err
	}

	env := protocol.Envelope{
		V:              protocol.Version,
		Type:           msgType,
		RoomID:         roomID,
		MsgID:          msgID,
		Ts:             ts,
		DeviceID:       deviceID,
		TargetDeviceID: targetDeviceID,
		FileID:         fileID,
		IV:             base64.RawURLEncoding.EncodeToString(iv),
		Ciphertext:     base64.RawURLEncoding.EncodeToString(ct),
	}
	res, err := c.postJSONEnvelope(ctx, relayURL, env)
	return res, msgID, ts, err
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
