package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"clipdrop/desktop/internal/protocol"
)

const (
	lanProbeTimeout      = 400 * time.Millisecond
	lanMaxTextBytes      = 393216
	lanMaxChunkBytes     = 1048592
	lanSendClientTimeout = 10 * time.Second
)

type lanAck struct {
	DeviceID string `json:"deviceId"`
	Name     string `json:"name,omitempty"`
	Status   string `json:"status"`
	Code     string `json:"code,omitempty"`
}

func sha256SumBytes(s string) [32]byte {
	return sha256.Sum256([]byte(s))
}

func verifyPCTokenConstTime(candidate, expected string) bool {
	if len(candidate) < 16 || len(expected) < 16 {
		return false
	}
	h1 := sha256SumBytes(candidate)
	h2 := sha256SumBytes(expected)
	return subtle.ConstantTimeCompare(h1[:], h2[:]) == 1
}

// StartLANServer starts the opt-in authenticated LAN direct HTTP listener.
// Callers must only invoke this when the user explicitly enables LAN mode.
func (c *Client) StartLANServer(listenAddr string) (string, error) {
	if strings.TrimSpace(listenAddr) == "" {
		listenAddr = ":0"
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return "", err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/lan/ping", c.handleLANPing)
	mux.HandleFunc("/api/lan/send", c.handleLANSend)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	c.mu.Lock()
	oldSrv := c.lanSrv
	c.lanSrv = srv
	c.lanAddr = ln.Addr().String()
	c.mu.Unlock()
	if oldSrv != nil {
		_ = oldSrv.Close()
	}

	go func() {
		_ = srv.Serve(ln)
	}()
	return ln.Addr().String(), nil
}

// StopLANServer gracefully shuts down the LAN direct HTTP listener if running.
func (c *Client) StopLANServer() {
	c.mu.Lock()
	srv := c.lanSrv
	c.lanSrv = nil
	c.lanAddr = ""
	c.mu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
}

// SetLANPeerEndpoint sets or clears an explicit direct LAN HTTP endpoint for a peer deviceId.
func (c *Client) SetLANPeerEndpoint(deviceID, endpoint string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg.LAN.PeerEndpoints == nil {
		c.cfg.LAN.PeerEndpoints = make(map[string]string)
	}
	trimmed := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if trimmed == "" {
		delete(c.cfg.LAN.PeerEndpoints, deviceID)
	} else {
		c.cfg.LAN.PeerEndpoints[deviceID] = trimmed
	}
}

func (c *Client) getLANPeerEndpoint(targetDeviceID string) string {
	if targetDeviceID == "" {
		return ""
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.cfg.LAN.PeerEndpoints == nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(c.cfg.LAN.PeerEndpoints[targetDeviceID]), "/")
}

func (c *Client) handleLANPing(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeLANJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	_, _, deviceID, deviceName, token, _, _ := c.snapshotAuth()
	if !verifyPCTokenConstTime(r.Header.Get("X-PC-Auth-Token"), token) {
		writeLANJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "UNAUTHORIZED", "error": "invalid token"})
		return
	}
	writeLANJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"deviceId": deviceID,
		"name":     deviceName,
	})
}

func (c *Client) handleLANSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeLANJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	_, roomID, deviceID, deviceName, token, _, key := c.snapshotAuth()
	if !verifyPCTokenConstTime(r.Header.Get("X-PC-Auth-Token"), token) {
		writeLANJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "UNAUTHORIZED", "error": "invalid token"})
		return
	}

	var (
		ackStatus = "ok"
		ackCode   = ""
		ackMsgID  = ""
	)
	captureAck := func(msgID, status, code string) {
		ackMsgID = msgID
		ackStatus = status
		ackCode = code
	}

	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/octet-stream") {
		env, err := parseLANBinaryHeaders(r.Header)
		if err != nil {
			writeLANJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_ENVELOPE", "error": err.Error()})
			return
		}
		if env.RoomID != roomID {
			writeLANJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_ENVELOPE", "error": "room mismatch"})
			return
		}
		limited := io.LimitReader(r.Body, lanMaxChunkBytes+1)
		rawBuf, err := io.ReadAll(limited)
		if err != nil {
			writeLANJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_ENVELOPE", "error": err.Error()})
			return
		}
		if len(rawBuf) > lanMaxChunkBytes {
			writeLANJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": "PAYLOAD_TOO_LARGE", "error": "chunk exceeds limit"})
			return
		}
		if len(rawBuf) < 16 {
			writeLANJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_ENVELOPE", "error": "chunk too small"})
			return
		}
		c.handleBinaryPayload(env, rawBuf, roomID, key, captureAck)
	} else {
		limited := io.LimitReader(r.Body, lanMaxTextBytes+1)
		rawBuf, err := io.ReadAll(limited)
		if err != nil {
			writeLANJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_ENVELOPE", "error": err.Error()})
			return
		}
		if len(rawBuf) > lanMaxTextBytes {
			writeLANJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "code": "PAYLOAD_TOO_LARGE", "error": "envelope exceeds limit"})
			return
		}
		c.handleTextPayload(rawBuf, nil, captureAck)
	}

	delivered := 0
	if ackStatus == "ok" || ackStatus == "locked" {
		delivered = 1
	}
	writeLANJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"msgId":        ackMsgID,
		"delivered":    delivered,
		"totalTargets": 1,
		"acks": []lanAck{{
			DeviceID: deviceID,
			Name:     deviceName,
			Status:   ackStatus,
			Code:     ackCode,
		}},
	})
}

func parseLANBinaryHeaders(h http.Header) (*protocol.Envelope, error) {
	if h.Get("X-Envelope-Version") != "1" || h.Get("X-Msg-Type") != "file-chunk" {
		return nil, errors.New("invalid envelope version or type")
	}
	idx, err := strconv.Atoi(h.Get("X-Chunk-Index"))
	if err != nil || idx < 0 {
		return nil, errors.New("invalid X-Chunk-Index")
	}
	total, err := strconv.Atoi(h.Get("X-Total-Chunks"))
	if err != nil || total < 1 || idx >= total {
		return nil, errors.New("invalid X-Total-Chunks")
	}
	ts, err := strconv.ParseInt(h.Get("X-Ts"), 10, 64)
	if err != nil || ts < 0 {
		return nil, errors.New("invalid X-Ts")
	}
	env := &protocol.Envelope{
		V:              1,
		Type:           "file-chunk",
		RoomID:         h.Get("X-Room-Id"),
		MsgID:          h.Get("X-Msg-Id"),
		FileID:         h.Get("X-File-Id"),
		ChunkIndex:     idx,
		TotalChunks:    total,
		Ts:             ts,
		IV:             h.Get("X-IV"),
		DeviceID:       h.Get("X-Device-Id"),
		TargetDeviceID: h.Get("X-Target-Device-Id"),
	}
	if err := protocol.ValidateEnvelope(env); err != nil {
		return nil, err
	}
	return env, nil
}

func writeLANJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// lanProbeHTTPClient reuses keep-alive TCP connections for peer LAN probes.
var lanProbeHTTPClient = &http.Client{
	Timeout: lanProbeTimeout,
	Transport: &http.Transport{
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     30 * time.Second,
	},
}

func (c *Client) probeLANPeer(ctx context.Context, endpoint, token string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, lanProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, endpoint+"/api/lan/ping", nil)
	if err != nil {
		return false
	}
	req.Header.Set("X-PC-Auth-Token", token)
	resp, err := lanProbeHTTPClient.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// shouldFallbackFromLAN returns true only on network/transport errors or 5xx responses,
// avoiding duplicate relay retries on explicit 4xx business/auth/rate-limit rejections.
func shouldFallbackFromLAN(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrDeviceOffline) {
		return false
	}
	var rlErr *RateLimitError
	if errors.As(err, &rlErr) {
		return false
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode >= 400 && httpErr.StatusCode < 500 {
		return false
	}
	return true
}

func (c *Client) trySendLANJSON(ctx context.Context, targetDeviceID, token string, raw []byte) (*SendResult, error, bool) {
	endpoint := c.getLANPeerEndpoint(targetDeviceID)
	if endpoint == "" || !c.probeLANPeer(ctx, endpoint, token) {
		return nil, nil, false
	}
	sendCtx, cancel := context.WithTimeout(ctx, lanSendClientTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(sendCtx, http.MethodPost, endpoint+"/api/lan/send", bytes.NewReader(raw))
	if err != nil {
		return nil, nil, false
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-PC-Auth-Token", token)
	}
	res, err := c.doSendRequest(req)
	if err != nil {
		if shouldFallbackFromLAN(err) {
			return nil, nil, false
		}
		return nil, err, true
	}
	return res, nil, true
}

func (c *Client) trySendLANBinaryChunk(
	ctx context.Context,
	targetDeviceID, token, roomID, deviceID, msgID, fileID string,
	chunkIndex, totalChunks int,
	ts int64,
	ivB64 string,
	ct []byte,
) (*SendResult, error, bool) {
	endpoint := c.getLANPeerEndpoint(targetDeviceID)
	if endpoint == "" || !c.probeLANPeer(ctx, endpoint, token) {
		return nil, nil, false
	}
	sendCtx, cancel := context.WithTimeout(ctx, lanSendClientTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(sendCtx, http.MethodPost, endpoint+"/api/lan/send", bytes.NewReader(ct))
	if err != nil {
		return nil, nil, false
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if token != "" {
		req.Header.Set("X-PC-Auth-Token", token)
	}
	req.Header.Set("X-Envelope-Version", "1")
	req.Header.Set("X-Msg-Type", "file-chunk")
	req.Header.Set("X-Room-Id", roomID)
	req.Header.Set("X-Msg-Id", msgID)
	req.Header.Set("X-File-Id", fileID)
	req.Header.Set("X-Chunk-Index", strconv.Itoa(chunkIndex))
	req.Header.Set("X-Total-Chunks", strconv.Itoa(totalChunks))
	req.Header.Set("X-Ts", strconv.FormatInt(ts, 10))
	req.Header.Set("X-IV", ivB64)
	if deviceID != "" {
		req.Header.Set("X-Device-Id", deviceID)
	}
	if targetDeviceID != "" {
		req.Header.Set("X-Target-Device-Id", targetDeviceID)
	}
	res, err := c.doSendRequest(req)
	if err != nil {
		if shouldFallbackFromLAN(err) {
			return nil, nil, false
		}
		return nil, err, true
	}
	return res, nil, true
}

func (c *Client) String() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return fmt.Sprintf("Client(device=%s, lan=%s)", c.cfg.Device.DeviceID, c.lanAddr)
}
