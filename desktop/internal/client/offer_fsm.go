package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"clipdrop/desktop/internal/protocol"
)

const (
	chunkSendConcurrency = 2
	chunkMaxRetries      = 3
)

// Explicit incoming offer lifecycle states (single source of truth).
const (
	OfferPending   = "pending"
	OfferAccepting = "accepting" // file-accept in-flight; accepts early file-meta
	OfferReceiving = "receiving"
	OfferDone      = "done"
	OfferExpired   = "expired"
	OfferCancelled = "cancelled"
)

func isAcceptableState(status string) bool {
	return status == OfferAccepting || status == OfferReceiving
}

// OfferFile computes SHA-256 and broadcasts an encrypted file-offer envelope to peers.
// Actual file bytes are only streamed after a peer sends file-accept.
// If ownedTempDir is non-empty, its lifecycle is managed by Client and deleted once the offer
// expires/cancels and all active transfers finish.
func (c *Client) OfferFile(ctx context.Context, filePath string, targetDeviceID string, ownedTempDir string) (*SendResult, error) {
	cleanupTemp := func() {
		if ownedTempDir != "" {
			_ = os.RemoveAll(ownedTempDir)
		}
	}
	f, err := os.Open(filePath)
	if err != nil {
		cleanupTemp()
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		cleanupTemp()
		return nil, err
	}
	if info.IsDir() {
		_ = f.Close()
		cleanupTemp()
		return nil, errors.New("暂不支持直接发送文件夹")
	}
	if info.Size() > maxUploadBytes {
		_ = f.Close()
		cleanupTemp()
		return nil, fmt.Errorf("文件超过上限 (%d MiB)", maxUploadBytes/(1024*1024))
	}

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		_ = f.Close()
		cleanupTemp()
		return nil, err
	}
	_ = f.Close()
	fullSHA := hex.EncodeToString(h.Sum(nil))

	_, _, deviceID, deviceName, _, _, _ := c.snapshotAuth()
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

	res, _, _, err := c.sendEncryptedEnvelope(ctx, "file-offer", fileID, targetDeviceID, offer)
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

// SendFile offers a local file to other online devices in the room (two-phase handshake).
func (c *Client) SendFile(ctx context.Context, filePath string, targetDeviceID string) (*SendResult, error) {
	return c.OfferFile(ctx, filePath, targetDeviceID, "")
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
	targetDeviceID := st.targetDeviceID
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
	_, _, _, _ = c.sendEncryptedEnvelope(ctx, "file-cancel", fileID, targetDeviceID, protocol.PlaintextFileCancel{
		FileID: fileID,
		Reason: "cancelled",
	})
	return nil
}

func (c *Client) IncomingOffers() []IncomingOffer {
	nowMs := time.Now().UnixMilli()
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]IncomingOffer, 0, len(c.incomingOffers))
	for _, o := range c.incomingOffers {
		if o.Status == OfferPending && nowMs > o.ExpiresAt {
			o.Status = OfferExpired
		}
		item := *o
		if item.Status == OfferAccepting {
			// Expose "receiving" to UI consumers for backward compatibility.
			item.Status = OfferReceiving
		}
		out = append(out, item)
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
			status = OfferCancelled
		} else if nowMs > st.meta.ExpiresAt {
			status = OfferExpired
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
	switch offer.Status {
	case OfferCancelled:
		c.mu.Unlock()
		return errors.New("发送端已取消该文件分享")
	case OfferAccepting, OfferReceiving:
		c.mu.Unlock()
		return errors.New("文件正在接收中")
	case OfferDone:
		c.mu.Unlock()
		return errors.New("该文件已接收完成")
	case OfferExpired:
		c.mu.Unlock()
		return errors.New("该文件分享已过期")
	}
	if nowMs > offer.ExpiresAt {
		offer.Status = OfferExpired
		c.mu.Unlock()
		return errors.New("该文件分享已过期")
	}
	senderDeviceID := offer.SenderDeviceID
	received := c.xfer.ReceivedChunks(offer.FileID, offer.Size, offer.ChunkSize, offer.SHA256)
	offer.Status = OfferAccepting
	offer.ReceivedChunks = len(received)
	offer.Error = ""
	c.mu.Unlock()

	_, _, deviceID, deviceName, _, _, _ := c.snapshotAuth()
	_, _, _, err := c.sendEncryptedEnvelope(ctx, "file-accept", fileID, senderDeviceID, protocol.PlaintextFileAccept{
		FileID:           fileID,
		ReceiverDeviceID: deviceID,
		ReceiverName:     deviceName,
		ReceivedChunks:   received,
	})
	if err != nil {
		c.rollbackAccept(fileID, err.Error())
		return err
	}

	c.mu.Lock()
	if offer, ok := c.incomingOffers[fileID]; ok && offer.Status == OfferAccepting {
		offer.Status = OfferReceiving
	}
	c.mu.Unlock()
	return nil
}

// rollbackAccept reverts an offer back to pending ONLY if it is still in OfferAccepting.
// If file-meta already arrived and transitioned it to OfferReceiving/OfferDone, rollback is ignored.
func (c *Client) rollbackAccept(fileID, reason string) {
	c.mu.Lock()
	if offer, ok := c.incomingOffers[fileID]; ok && offer.Status == OfferAccepting {
		offer.Status = OfferPending
		offer.Error = reason
	}
	c.mu.Unlock()
}

func (c *Client) DismissIncomingOffer(fileID string) {
	c.mu.Lock()
	delete(c.incomingOffers, fileID)
	c.mu.Unlock()
	c.xfer.Abort(fileID)
}

func (c *Client) handleIncomingOffer(env *protocol.Envelope, offer protocol.PlaintextFileOffer) {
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
		Status:         OfferPending,
	}
	c.mu.Lock()
	c.incomingOffers[offer.FileID] = &item
	cb := c.OnFileOffer
	c.mu.Unlock()
	if cb != nil {
		cb(item)
	}
}

func (c *Client) handleFileAccept(ws *WSConn, env *protocol.Envelope, acc protocol.PlaintextFileAccept) {
	c.handleFileAcceptWithAck(func(msgID, status, code string) {
		c.sendAck(ws, msgID, status, code)
	}, env, acc)
}

func (c *Client) handleFileAcceptWithAck(ack func(msgID, status, code string), env *protocol.Envelope, acc protocol.PlaintextFileAccept) {
	receiverID := acc.ReceiverDeviceID
	if receiverID == "" {
		receiverID = env.DeviceID
	}
	if receiverID == "" {
		ack(env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	c.mu.Lock()
	st, ok := c.outgoingOffers[acc.FileID]
	if !ok || st.cancelled {
		c.mu.Unlock()
		ack(env.MsgID, "error", "OFFER_CANCELLED")
		return
	}
	if time.Now().UnixMilli() > st.meta.ExpiresAt {
		c.mu.Unlock()
		ack(env.MsgID, "error", "OFFER_EXPIRED")
		return
	}
	// Deduplicate concurrent accept from the same receiver to prevent part-file clobbering.
	if _, alreadyStreaming := st.cancelFuncs[receiverID]; alreadyStreaming {
		c.mu.Unlock()
		ack(env.MsgID, "ok", "")
		return
	}
	// Atomically reserve transfer slot under lock so cleanupExpiredOffers cannot remove ownedTempDir
	transferKey := receiverID
	tCtx, cancel := context.WithCancel(context.Background())
	st.activeTransfers++
	st.cancelFuncs[transferKey] = cancel
	c.mu.Unlock()

	ack(env.MsgID, "ok", "")
	go c.streamOfferToPeer(st, receiverID, transferKey, tCtx, cancel, acc.ReceivedChunks)
}

func (c *Client) handleFileMeta(ws *WSConn, env *protocol.Envelope, meta protocol.PlaintextFileMeta) {
	c.handleFileMetaWithAck(func(msgID, status, code string) {
		c.sendAck(ws, msgID, status, code)
	}, env, meta)
}

func (c *Client) handleFileMetaWithAck(ack func(msgID, status, code string), env *protocol.Envelope, meta protocol.PlaintextFileMeta) {
	c.mu.Lock()
	offer, ok := c.incomingOffers[meta.FileID]
	accepted := ok && isAcceptableState(offer.Status)
	if accepted && offer.Status == OfferAccepting {
		// Transition Accepting -> Receiving immediately so a late rollbackAccept cannot revert it.
		offer.Status = OfferReceiving
	}
	c.mu.Unlock()
	if !accepted {
		ack(env.MsgID, "error", "NOT_ACCEPTED")
		return
	}
	if err := c.xfer.RegisterMeta(meta); err != nil {
		log.Printf("REGISTER_META_ERROR fileId=%s: %v", meta.FileID, err)
		c.handleIncomingCancel(meta.FileID, "文件元信息校验失败")
		ack(env.MsgID, "error", "INVALID_ENVELOPE")
		return
	}
	ack(env.MsgID, "ok", "")
}

func (c *Client) handleIncomingCancel(fileID, reason string) {
	c.mu.Lock()
	if o, ok := c.incomingOffers[fileID]; ok && o.Status != OfferDone {
		o.Status = OfferCancelled
		o.Error = reason
	}
	c.mu.Unlock()
	c.xfer.Abort(fileID)
}

func (c *Client) handlePeerOffline(deviceID string) {
	var abortIDs []string
	c.mu.Lock()
	for id, o := range c.incomingOffers {
		if o.SenderDeviceID == deviceID && o.Status != OfferDone {
			o.Status = OfferCancelled
			o.Error = "发送端已离线"
			abortIDs = append(abortIDs, id)
		}
	}
	c.mu.Unlock()
	for _, id := range abortIDs {
		c.xfer.Abort(id)
	}
}

func (c *Client) streamOfferToPeer(st *outgoingOfferState, receiverDeviceID string, transferKey string, tCtx context.Context, cancel context.CancelFunc, skipChunks ...[]int) {
	c.mu.RLock()
	filePath := st.filePath
	meta := st.meta
	c.mu.RUnlock()

	var resumeSkip []int
	if len(skipChunks) > 0 {
		resumeSkip = skipChunks[0]
	}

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

	err := c.streamFileBytes(tCtx, filePath, meta, receiverDeviceID, resumeSkip)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Printf("STREAM_OFFER_ERROR fileId=%s peer=%s: %v", meta.FileID, receiverDeviceID, err)
			cancelCtx, cancelTimeout := context.WithTimeout(context.Background(), 10*time.Second)
			_, _, _, cancelErr := c.sendEncryptedEnvelope(cancelCtx, "file-cancel", meta.FileID, receiverDeviceID, protocol.PlaintextFileCancel{
				FileID: meta.FileID,
				Reason: "transfer_failed",
			})
			cancelTimeout()
			if cancelErr != nil {
				log.Printf("STREAM_CANCEL_NOTIFY_ERROR fileId=%s peer=%s: %v", meta.FileID, receiverDeviceID, cancelErr)
			}
		}
		return
	}
	c.mu.Lock()
	st.completedCount++
	c.mu.Unlock()
}

func (c *Client) streamFileBytes(ctx context.Context, filePath string, meta protocol.PlaintextFileOffer, targetDeviceID string, skipChunks ...[]int) error {
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	_, _, _, err = c.sendEncryptedEnvelope(ctx, "file-meta", meta.FileID, targetDeviceID, protocol.PlaintextFileMeta{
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

	skipSet := make(map[int]bool)
	if len(skipChunks) > 0 {
		for _, idx := range skipChunks[0] {
			if idx >= 0 && idx < meta.TotalChunks {
				skipSet[idx] = true
			}
		}
	}

	pendingIndices := make([]int, 0, meta.TotalChunks)
	for idx := 0; idx < meta.TotalChunks; idx++ {
		if !skipSet[idx] {
			pendingIndices = append(pendingIndices, idx)
		}
	}
	if len(pendingIndices) == 0 {
		return nil
	}

	relayURL, roomID, deviceID, _, token, _, key := c.snapshotAuth()
	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()

	workers := chunkSendConcurrency
	if len(pendingIndices) < workers {
		workers = len(pendingIndices)
	}
	if workers < 1 {
		workers = 1
	}

	jobs := make(chan int, len(pendingIndices))
	for _, idx := range pendingIndices {
		jobs <- idx
	}
	close(jobs)

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	setErr := func(err error) {
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
			cancelStream()
		}
		errMu.Unlock()
	}

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, meta.ChunkSize)
			for idx := range jobs {
				if streamCtx.Err() != nil {
					return
				}
				offset := int64(idx) * int64(meta.ChunkSize)
				wantLen := int64(meta.ChunkSize)
				if idx == meta.TotalChunks-1 {
					wantLen = meta.Size - offset
				}
				chunkPlain := buf[:wantLen]
				if wantLen > 0 {
					n, readErr := f.ReadAt(chunkPlain, offset)
					if readErr != nil && !errors.Is(readErr, io.EOF) {
						setErr(readErr)
						return
					}
					if int64(n) != wantLen {
						setErr(io.ErrUnexpectedEOF)
						return
					}
				}
				if err := c.sendChunkWithRetry(streamCtx, relayURL, token, roomID, deviceID, targetDeviceID, key, meta, idx, chunkPlain); err != nil {
					setErr(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return streamCtx.Err()
}

func (c *Client) sendChunkWithRetry(
	ctx context.Context,
	relayURL, token, roomID, deviceID, targetDeviceID string,
	key []byte,
	meta protocol.PlaintextFileOffer,
	idx int,
	chunkPlain []byte,
) error {
	var lastErr error
	for attempt := 0; attempt < chunkMaxRetries; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msgID := randomID(12)
		ts := time.Now().UnixMilli()
		aad := protocol.MakeAAD(roomID, "file-chunk", msgID, meta.FileID, idx, ts)
		iv, ct, err := protocol.EncryptGCM(key, chunkPlain, aad)
		if err != nil {
			return err
		}
		_, err = c.postBinaryChunk(ctx, relayURL, token, roomID, deviceID, targetDeviceID, msgID, meta.FileID, idx, meta.TotalChunks, ts, iv, ct)
		if err == nil {
			return nil
		}
		lastErr = err
		if attempt < chunkMaxRetries-1 {
			backoff := time.Duration(400*(attempt+1)) * time.Millisecond
			var rlErr *RateLimitError
			if errors.As(err, &rlErr) && rlErr.RetryAfter > 0 {
				backoff = rlErr.RetryAfter
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}
		}
	}
	return lastErr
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
	var pauseIDs []string
	c.mu.Lock()
	for id, o := range c.incomingOffers {
		if isAcceptableState(o.Status) {
			o.Status = OfferCancelled
			o.Error = "网络连接中断，传输已中止"
			pauseIDs = append(pauseIDs, id)
		}
	}
	c.mu.Unlock()
	for _, id := range pauseIDs {
		c.xfer.Pause(id)
	}
}
