/**
 * Explicit transfer state machine & replay guard for ClipDrop PWA.
 * Zero DOM dependencies — directly testable in Node.js.
 */

export const OFFER_STATUS = Object.freeze({
  PENDING: "pending",
  ACCEPTING: "accepting",
  RECEIVING: "receiving",
  DONE: "done",
  EXPIRED: "expired",
  CANCELLED: "cancelled"
});

export const MAX_FILE_BYTES = 200 * 1024 * 1024;
export const OFFER_TTL_MS = 5 * 60 * 1000;
export const REPLAY_WINDOW_MS = 5 * 60 * 1000;
export const RECEIVE_STALL_TIMEOUT_MS = 30_000;

const RE_SHA256_HEX = /^[0-9a-fA-F]{64}$/;

export function isAcceptableStatus(status) {
  return status === OFFER_STATUS.ACCEPTING || status === OFFER_STATUS.RECEIVING;
}

export function isValidSha256Hex(s) {
  return typeof s === "string" && RE_SHA256_HEX.test(s);
}

/**
 * Amortized O(1) replay guard enforcing ±windowMs timestamp skew and msgId dedup.
 */
export class ReplayGuard {
  constructor(windowMs = REPLAY_WINDOW_MS) {
    this.windowMs = windowMs;
    this.seen = new Map();
    this.ops = 0;
    this.lastClean = 0;
  }

  check(msgId, ts, now = Date.now()) {
    if (!msgId || !Number.isFinite(ts) || Math.abs(now - ts) > this.windowMs) {
      return false;
    }
    this.ops += 1;
    if (this.ops >= 64 || now - this.lastClean >= 10_000) {
      for (const [id, seenAt] of this.seen.entries()) {
        if (now - seenAt > this.windowMs) this.seen.delete(id);
      }
      this.lastClean = now;
      this.ops = 0;
    }
    const prev = this.seen.get(msgId);
    if (prev !== undefined) {
      if (now - prev <= this.windowMs) return false;
      this.seen.delete(msgId);
    }
    this.seen.set(msgId, now);
    return true;
  }

  clear() {
    this.seen.clear();
    this.ops = 0;
    this.lastClean = 0;
  }
}

/**
 * Single source of truth for incoming & outgoing file offers/transfers.
 * Replaces parallel incomingOffers / acceptedFiles / incomingTransfers containers.
 */
export class TransferStore {
  constructor() {
    /** @type {Map<string, any>} */
    this.incoming = new Map();
    /** @type {Map<string, any>} */
    this.outgoing = new Map();
  }

  clear() {
    for (const o of this.incoming.values()) this._releaseIncomingBuffer(o);
    for (const st of this.outgoing.values()) this._abortControllers(st);
    this.incoming.clear();
    this.outgoing.clear();
  }

  hasActiveTransfers() {
    for (const st of this.outgoing.values()) {
      if (st.activeTransfers > 0) return true;
    }
    for (const o of this.incoming.values()) {
      if (isAcceptableStatus(o.status)) return true;
    }
    return false;
  }

  // ---- Incoming FSM ----

  receiveOffer(offer, senderDeviceId, now = Date.now()) {
    const prev = this.incoming.get(offer.fileId);
    if (prev) this._releaseIncomingBuffer(prev);
    const entry = {
      ...offer,
      senderDeviceId: offer.senderDeviceId || senderDeviceId || "",
      expiresAt: offer.expiresAt || now + OFFER_TTL_MS,
      status: OFFER_STATUS.PENDING,
      receivedChunks: 0,
      lastProgressAt: 0,
      error: "",
      transfer: null
    };
    this.incoming.set(offer.fileId, entry);
    return entry;
  }

  beginAccept(fileId, now = Date.now()) {
    const o = this.incoming.get(fileId);
    if (!o) return { ok: false, reason: "NOT_FOUND" };
    if (o.status !== OFFER_STATUS.PENDING) return { ok: false, reason: "INVALID_STATE" };
    if (now > o.expiresAt) {
      o.status = OFFER_STATUS.EXPIRED;
      return { ok: false, reason: "OFFER_EXPIRED" };
    }
    if (o.size > MAX_FILE_BYTES) {
      return { ok: false, reason: "PAYLOAD_TOO_LARGE" };
    }
    o.status = OFFER_STATUS.ACCEPTING;
    o.receivedChunks = 0;
    o.lastProgressAt = now;
    o.error = "";
    return { ok: true, offer: o };
  }

  confirmAccept(fileId, now = Date.now()) {
    const o = this.incoming.get(fileId);
    if (o && o.status === OFFER_STATUS.ACCEPTING) {
      o.status = OFFER_STATUS.RECEIVING;
      o.lastProgressAt = now;
    }
  }

  /**
   * Only reverts ACCEPTING -> PENDING. If file-meta already arrived and moved
   * the offer into RECEIVING or DONE, late rollback is safely ignored.
   */
  rollbackAccept(fileId, errorMsg) {
    const o = this.incoming.get(fileId);
    if (o && o.status === OFFER_STATUS.ACCEPTING) {
      o.status = OFFER_STATUS.PENDING;
      o.error = errorMsg || "";
      return true;
    }
    return false;
  }

  validateIncomingMeta(meta) {
    const o = this.incoming.get(meta?.fileId);
    if (!o || !isAcceptableStatus(o.status)) {
      return { ok: false, code: "NOT_ACCEPTED" };
    }
    if (
      !Number.isInteger(meta.totalChunks) ||
      meta.totalChunks < 1 ||
      !Number.isInteger(meta.chunkSize) ||
      meta.chunkSize < 1 ||
      meta.size < 0 ||
      !isValidSha256Hex(meta.sha256)
    ) {
      return { ok: false, code: "INVALID_ENVELOPE" };
    }
    if (meta.size > MAX_FILE_BYTES) {
      return { ok: false, code: "PAYLOAD_TOO_LARGE" };
    }
    const expectedChunks = meta.size > 0 ? Math.ceil(meta.size / meta.chunkSize) : 1;
    if (meta.totalChunks !== expectedChunks) {
      return { ok: false, code: "INVALID_ENVELOPE" };
    }
    return { ok: true, offer: o };
  }

  registerIncomingMeta(meta, sink = null, now = Date.now(), initialReceivedChunks = []) {
    const check = this.validateIncomingMeta(meta);
    if (!check.ok) return check;
    const o = check.offer;
    this._releaseIncomingBuffer(o, true);
    const receivedFlags = new Uint8Array(meta.totalChunks); // 0=missing, 1=writing, 2=written
    let receivedCount = 0;
    if (Array.isArray(initialReceivedChunks)) {
      for (const idx of initialReceivedChunks) {
        if (Number.isInteger(idx) && idx >= 0 && idx < meta.totalChunks && receivedFlags[idx] === 0) {
          receivedFlags[idx] = 2;
          receivedCount += 1;
        }
      }
    }
    o.status = OFFER_STATUS.RECEIVING;
    o.receivedChunks = receivedCount;
    o.lastProgressAt = now;
    o.transfer = {
      meta,
      sink,
      chunks: sink ? null : new Array(meta.totalChunks),
      receivedFlags,
      receivedCount,
      finalizing: false
    };
    return { ok: true, offer: o };
  }

  /**
   * Synchronous validation + slot reservation before async sink.write().
   * Prevents concurrent chunk handlers from double-writing or triggering early finalize().
   */
  beginIncomingChunk(fileId, chunkIndex, plainBytes) {
    const o = this.incoming.get(fileId);
    if (!o || !isAcceptableStatus(o.status)) {
      return { ok: false, code: "NOT_ACCEPTED" };
    }
    const tr = o.transfer;
    if (!tr || chunkIndex < 0 || chunkIndex >= tr.meta.totalChunks) {
      return { ok: false, code: "INVALID_ENVELOPE" };
    }
    const offset = chunkIndex * tr.meta.chunkSize;
    const expectedLen =
      chunkIndex === tr.meta.totalChunks - 1 ? tr.meta.size - offset : tr.meta.chunkSize;
    if (plainBytes.byteLength !== expectedLen) {
      return { ok: false, code: "INVALID_ENVELOPE" };
    }
    if (tr.receivedFlags[chunkIndex] !== 0) {
      return { ok: true, duplicate: true, offer: o, transfer: tr };
    }
    tr.receivedFlags[chunkIndex] = 1;
    if (tr.chunks) tr.chunks[chunkIndex] = plainBytes;
    return { ok: true, duplicate: false, offer: o, transfer: tr };
  }

  /**
   * Called strictly AFTER async sink.write() completes.
   * Returns shouldFinalize=true at most once (guarded by tr.finalizing).
   */
  commitIncomingChunk(fileId, chunkIndex, now = Date.now()) {
    const o = this.incoming.get(fileId);
    const tr = o?.transfer;
    if (!o || !tr || !isAcceptableStatus(o.status)) {
      return { ok: false, shouldFinalize: false };
    }
    if (tr.receivedFlags[chunkIndex] === 1) {
      tr.receivedFlags[chunkIndex] = 2;
      tr.receivedCount += 1;
      o.receivedChunks = tr.receivedCount;
      o.lastProgressAt = now;
    }
    const shouldFinalize = tr.receivedCount === tr.meta.totalChunks && !tr.finalizing;
    if (shouldFinalize) {
      tr.finalizing = true;
    }
    return { ok: true, shouldFinalize, offer: o, transfer: tr };
  }

  /**
   * Convenience synchronous helper for in-memory tests without async sink.
   */
  recordIncomingChunk(fileId, chunkIndex, plainBytes) {
    const b = this.beginIncomingChunk(fileId, chunkIndex, plainBytes);
    if (!b.ok) return b;
    if (b.duplicate) {
      return { ok: true, duplicate: true, complete: false, offer: b.offer, transfer: b.transfer };
    }
    const c = this.commitIncomingChunk(fileId, chunkIndex);
    return {
      ok: true,
      duplicate: false,
      complete: c.shouldFinalize,
      offer: b.offer,
      transfer: b.transfer
    };
  }

  completeIncoming(fileId) {
    const o = this.incoming.get(fileId);
    if (!o) return;
    if (o.transfer) {
      o.receivedChunks = o.transfer.meta.totalChunks;
    }
    o.status = OFFER_STATUS.DONE;
    this._releaseIncomingBuffer(o);
  }

  cancelIncoming(fileId, reason, preservePartial = false) {
    const o = this.incoming.get(fileId);
    if (!o) return false;
    this._releaseIncomingBuffer(o, preservePartial);
    if (o.status !== OFFER_STATUS.DONE) {
      o.status = OFFER_STATUS.CANCELLED;
      o.error = reason || "已取消";
      return true;
    }
    return false;
  }

  pauseIncoming(fileId, reason) {
    return this.cancelIncoming(fileId, reason || "传输已暂停，可重试续传", true);
  }

  dismissIncoming(fileId) {
    const o = this.incoming.get(fileId);
    if (o) this._releaseIncomingBuffer(o, false);
    return this.incoming.delete(fileId);
  }

  listReceivedChunks(fileId) {
    const tr = this.incoming.get(fileId)?.transfer;
    if (!tr) return [];
    const out = [];
    for (let i = 0; i < tr.receivedFlags.length; i++) {
      if (tr.receivedFlags[i] === 2) out.push(i);
    }
    return out;
  }

  expirePendingIncoming(now = Date.now()) {
    let changed = false;
    for (const o of this.incoming.values()) {
      if (o.status === OFFER_STATUS.PENDING && now > o.expiresAt) {
        o.status = OFFER_STATUS.EXPIRED;
        changed = true;
      }
    }
    return changed;
  }

  expireStalledIncoming(now = Date.now(), timeoutMs = RECEIVE_STALL_TIMEOUT_MS) {
    let changed = false;
    for (const o of this.incoming.values()) {
      if (!isAcceptableStatus(o.status)) continue;
      if (!o.lastProgressAt) {
        o.lastProgressAt = now;
        continue;
      }
      if (o.transfer?.finalizing) continue;
      if (now - o.lastProgressAt >= timeoutMs) {
        this._releaseIncomingBuffer(o, true);
        o.status = OFFER_STATUS.CANCELLED;
        o.error = "传输超时，已中止接收";
        changed = true;
      }
    }
    return changed;
  }

  // ---- Outgoing FSM ----

  addOutgoing(meta, file, targetDeviceId = "") {
    const st = {
      meta,
      file,
      targetDeviceId,
      cancelled: false,
      activeTransfers: 0,
      completedCount: 0,
      controllers: new Map(), // receiverDeviceId -> AbortController (dedup per peer)
      progress: new Map() // receiverDeviceId -> { completed, total, pct }
    };
    this.outgoing.set(meta.fileId, st);
    return st;
  }

  /**
   * Deduplicates concurrent accepts from the same receiverDeviceId.
   */
  beginOutgoingStream(fileId, receiverDeviceId, now = Date.now()) {
    const st = this.outgoing.get(fileId);
    if (!st || st.cancelled) return { ok: false, code: "OFFER_CANCELLED" };
    if (now > st.meta.expiresAt) return { ok: false, code: "OFFER_EXPIRED" };
    if (!receiverDeviceId) return { ok: false, code: "INVALID_ENVELOPE" };
    if (st.controllers.has(receiverDeviceId)) {
      return { ok: true, duplicate: true, offer: st };
    }
    const controller = new AbortController();
    st.controllers.set(receiverDeviceId, controller);
    st.progress.set(receiverDeviceId, { completed: 0, total: st.meta.totalChunks, pct: 0 });
    st.activeTransfers += 1;
    return { ok: true, duplicate: false, offer: st, controller };
  }

  updateOutgoingProgress(fileId, receiverDeviceId, completed) {
    const st = this.outgoing.get(fileId);
    if (!st) return;
    const total = st.meta.totalChunks || 1;
    const pct = Math.min(100, Math.round((completed / total) * 100));
    st.progress.set(receiverDeviceId, { completed, total, pct });
  }

  finishOutgoingStream(fileId, receiverDeviceId, succeeded) {
    const st = this.outgoing.get(fileId);
    if (!st) return;
    st.controllers.delete(receiverDeviceId);
    st.progress.delete(receiverDeviceId);
    st.activeTransfers = Math.max(0, st.activeTransfers - 1);
    if (succeeded) st.completedCount += 1;
  }

  cancelOutgoing(fileId) {
    const st = this.outgoing.get(fileId);
    if (!st) return null;
    st.cancelled = true;
    this._abortControllers(st);
    return st;
  }

  // ---- Cross-cutting lifecycle events ----

  handlePeerOffline(deviceId) {
    let changed = false;
    for (const o of this.incoming.values()) {
      if (o.senderDeviceId === deviceId && o.status !== OFFER_STATUS.DONE) {
        this._releaseIncomingBuffer(o);
        o.status = OFFER_STATUS.CANCELLED;
        o.error = "发送端已离线";
        changed = true;
      }
    }
    return changed;
  }

  abortAllOnDisconnect() {
    let incomingChanged = false;
    for (const st of this.outgoing.values()) {
      st.cancelled = true;
      this._abortControllers(st);
    }
    for (const o of this.incoming.values()) {
      if (isAcceptableStatus(o.status)) {
        this._releaseIncomingBuffer(o, true);
        o.status = OFFER_STATUS.CANCELLED;
        o.error = "网络连接中断，传输已中止";
        incomingChanged = true;
      }
    }
    return incomingChanged;
  }

  _abortControllers(st) {
    for (const ctrl of st.controllers.values()) {
      try {
        ctrl.abort();
      } catch {
        // Ignore
      }
    }
    st.controllers.clear();
    st.progress.clear();
  }

  _releaseIncomingBuffer(o, preservePartial = false) {
    const tr = o?.transfer;
    if (!tr) return;
    if (tr.chunks) tr.chunks.length = 0;
    if (preservePartial && tr.sink && typeof tr.sink.pause === "function") {
      try {
        tr.sink.pause();
      } catch {
        // Ignore
      }
    } else if (tr.sink && typeof tr.sink.abort === "function") {
      try {
        tr.sink.abort();
      } catch {
        // Ignore
      }
    }
    o.transfer = null;
  }
}

export function buildAcceptPayload(fileId, receiverDeviceId, receiverName, receivedChunks = []) {
  const payload = { fileId, receiverDeviceId, receiverName };
  if (Array.isArray(receivedChunks) && receivedChunks.length > 0) {
    const sorted = [...new Set(receivedChunks.filter((i) => Number.isInteger(i) && i >= 0))].sort(
      (a, b) => a - b
    );
    if (sorted.length > 0) payload.receivedChunks = sorted;
  }
  return payload;
}
