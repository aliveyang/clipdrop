import { encryptBytes, encryptJson, randomId } from "./crypto.js";

export function friendlyError(codeOrMsg) {
  const map = {
    DEVICE_OFFLINE: "目标设备当前离线，请确认对方已在线",
    ACK_TIMEOUT: "对方设备响应超时，请稍后重试",
    RATE_LIMITED: "发送太频繁，请稍等片刻再试",
    PAYLOAD_TOO_LARGE: "内容或文件过大，超出限制",
    ROOM_NOT_FOUND: "配对已失效，请重新扫描电脑二维码",
    UNAUTHORIZED: "鉴权失败，请重新扫描电脑二维码绑定",
    DECRYPT_FAILED: "密钥不匹配，请重新扫码绑定",
    OFFER_EXPIRED: "该文件分享已过期",
    OFFER_CANCELLED: "发送端已取消该文件分享",
    NOT_ACCEPTED: "接收端未确认接收该文件"
  };
  return map[codeOrMsg] || codeOrMsg || "网络异常，请稍后重试";
}

const FETCH_TIMEOUT_MS = 25_000;
const NON_RETRYABLE_STATUSES = new Set([400, 403, 409, 413]);

function makeTimeoutSignal(parentSignal, timeoutMs = FETCH_TIMEOUT_MS) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(new Error("请求超时")), timeoutMs);
  const cleanup = () => clearTimeout(timer);
  if (parentSignal) {
    if (parentSignal.aborted) {
      cleanup();
      controller.abort(parentSignal.reason);
      return { signal: controller.signal, cleanup };
    }
    const onAbort = () => {
      cleanup();
      controller.abort(parentSignal.reason);
    };
    parentSignal.addEventListener("abort", onAbort, { once: true });
    return {
      signal: controller.signal,
      cleanup: () => {
        cleanup();
        parentSignal.removeEventListener("abort", onAbort);
      }
    };
  }
  return { signal: controller.signal, cleanup };
}

function parseRetryAfterMs(headerVal) {
  const secs = Number.parseInt(String(headerVal || "").trim(), 10);
  if (!Number.isFinite(secs) || secs <= 0) return 1000;
  return Math.min(30_000, secs * 1000);
}

/**
 * Unified encrypted JSON envelope sender (replaces 5 duplicated fetch+encrypt blocks).
 */
export async function sendEncryptedEnvelope(
  auth,
  { type, fileId = "", targetDeviceId = "", plaintext, signal, allowOfflineStatus = false }
) {
  const msgId = randomId(12);
  const ts = Date.now();
  const enc = await encryptJson(auth.cryptoKey, plaintext, {
    roomId: auth.roomId,
    msgType: type,
    msgId,
    fileId: fileId || "-",
    chunkIndex: 0,
    ts
  });

  const body = {
    v: 1,
    type,
    roomId: auth.roomId,
    msgId,
    deviceId: auth.deviceId,
    ts,
    iv: enc.ivBase64url,
    ciphertext: enc.ciphertextBase64url
  };
  if (fileId) body.fileId = fileId;
  if (targetDeviceId) body.targetDeviceId = targetDeviceId;

  const { signal: reqSignal, cleanup } = makeTimeoutSignal(signal, FETCH_TIMEOUT_MS);
  let res;
  try {
    res = await fetch("/api/send", {
      method: "POST",
      signal: reqSignal,
      headers: {
        "Content-Type": "application/json",
        ...(auth.pwaAuthToken ? { "X-PWA-Auth-Token": auth.pwaAuthToken } : {})
      },
      body: JSON.stringify(body)
    });
  } finally {
    cleanup();
  }

  if (allowOfflineStatus && res.status === 409) {
    return { offline: true, msgId, ts };
  }
  if (!res.ok) {
    const e = await res.json().catch(() => ({}));
    throw new Error(friendlyError(e.code || `HTTP ${res.status}`));
  }
  const out = await res.json();
  if (!out.delivered || out.delivered < 1) {
    const code = (out.acks && out.acks[0] && out.acks[0].code) || "ACK_TIMEOUT";
    throw new Error(friendlyError(code));
  }
  return { offline: false, msgId, ts, result: out };
}

/**
 * Sends a single encrypted binary chunk with up to 3 retries and exponential backoff.
 */
export async function sendEncryptedBinaryChunk(
  auth,
  { fileId, chunkIndex, totalChunks, targetDeviceId, plainBytes, signal }
) {
  let lastErr;
  for (let attempt = 0; attempt < 3; attempt++) {
    if (signal?.aborted) throw new DOMException("Aborted", "AbortError");
    const msgId = randomId(12);
    const ts = Date.now();
    const encChunk = await encryptBytes(auth.cryptoKey, plainBytes, {
      roomId: auth.roomId,
      msgType: "file-chunk",
      msgId,
      fileId,
      chunkIndex,
      ts
    });
    const { signal: reqSignal, cleanup } = makeTimeoutSignal(signal, FETCH_TIMEOUT_MS);
    try {
      let res;
      try {
        res = await fetch("/api/send", {
          method: "POST",
          signal: reqSignal,
          headers: {
            ...(auth.pwaAuthToken ? { "X-PWA-Auth-Token": auth.pwaAuthToken } : {}),
            "Content-Type": "application/octet-stream",
            "X-Envelope-Version": "1",
            "X-Msg-Type": "file-chunk",
            "X-Room-Id": auth.roomId,
            "X-Msg-Id": msgId,
            "X-File-Id": fileId,
            "X-Chunk-Index": String(chunkIndex),
            "X-Total-Chunks": String(totalChunks),
            "X-Ts": String(ts),
            "X-IV": encChunk.ivBase64url,
            "X-Device-Id": auth.deviceId,
            "X-Target-Device-Id": targetDeviceId
          },
          body: encChunk.ciphertext
        });
      } finally {
        cleanup();
      }
      if (!res.ok) {
        const e = await res.json().catch(() => ({}));
        const err = new Error(friendlyError(e.code || `分块 ${chunkIndex + 1} 失败 (HTTP ${res.status})`));
        err.status = res.status;
        if (NON_RETRYABLE_STATUSES.has(res.status)) {
          err.nonRetryable = true;
        }
        if (res.status === 429) {
          err.retryAfterMs = parseRetryAfterMs(res.headers?.get?.("Retry-After"));
        }
        throw err;
      }
      const out = await res.json();
      if (!out.delivered || out.delivered < 1) {
        const code = (out.acks && out.acks[0] && out.acks[0].code) || "ACK_TIMEOUT";
        throw new Error(friendlyError(code));
      }
      return out;
    } catch (err) {
      if (signal?.aborted || err?.nonRetryable) throw err;
      lastErr = err;
      if (attempt < 2) {
        const waitMs = err?.retryAfterMs || 400 * (attempt + 1);
        await new Promise((r) => setTimeout(r, waitMs));
      }
    }
  }
  throw lastErr;
}

/**
 * Managed bidirectional WebSocket session with heartbeat and exponential backoff reconnect.
 */
export class WsSession {
  constructor({ onOpen, onTextFrame, onBinaryFrame, onDisconnect, onRevoked }) {
    this.onOpen = onOpen;
    this.onTextFrame = onTextFrame;
    this.onBinaryFrame = onBinaryFrame;
    this.onDisconnect = onDisconnect;
    this.onRevoked = onRevoked;
    this.ws = null;
    this.pingTimer = null;
    this.reconnectTimer = null;
    this.backoffMs = 1000;
    this.stopped = false;
    this.auth = null;
  }

  isOpen() {
    return Boolean(this.ws && this.ws.readyState === WebSocket.OPEN);
  }

  isConnecting() {
    return Boolean(this.ws && this.ws.readyState === WebSocket.CONNECTING);
  }

  isActive() {
    return Boolean(
      this.ws &&
        (this.ws.readyState === WebSocket.OPEN || this.ws.readyState === WebSocket.CONNECTING)
    );
  }

  sendJson(obj) {
    if (this.isOpen()) {
      this.ws.send(JSON.stringify(obj));
    }
  }

  sendAck(msgId, status = "ok", code = "") {
    if (!this.auth) return;
    this.sendJson({
      v: 1,
      type: "ack",
      roomId: this.auth.roomId,
      msgId,
      ts: Date.now(),
      deviceId: this.auth.deviceId,
      status,
      ...(code ? { code } : {})
    });
  }

  close() {
    this.stopped = true;
    if (this.pingTimer) {
      clearInterval(this.pingTimer);
      this.pingTimer = null;
    }
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.ws) {
      try {
        this.ws.close(1000, "client_reset");
      } catch {
        // Ignore
      }
      this.ws = null;
    }
  }

  connect(auth) {
    if (!auth?.roomId || !auth?.pwaAuthToken || !auth?.deviceId) return;
    this.close();
    this.auth = auth;
    this.stopped = false;

    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const qs = new URLSearchParams({
      roomId: auth.roomId,
      deviceId: auth.deviceId,
      name: auth.deviceName
    });
    const wsUrl = `${proto}//${location.host}/ws/pwa?${qs.toString()}`;
    const ws = new WebSocket(wsUrl, ["clipdrop.v1", `auth.${auth.pwaAuthToken}`]);
    ws.binaryType = "arraybuffer";
    this.ws = ws;

    ws.addEventListener("open", () => {
      if (this.ws !== ws) return;
      this.backoffMs = 1000;
      this.onOpen?.();
      if (this.pingTimer) clearInterval(this.pingTimer);
      this.pingTimer = setInterval(() => {
        this.sendJson({ v: 1, type: "ping", roomId: auth.roomId, msgId: "ping", ts: Date.now() });
      }, 25_000);
    });

    ws.addEventListener("message", async (ev) => {
      if (this.ws !== ws) return;
      try {
        if (typeof ev.data === "string") {
          await this.onTextFrame?.(ev.data);
        } else if (ev.data instanceof ArrayBuffer) {
          await this.onBinaryFrame?.(ev.data);
        } else if (ev.data instanceof Blob) {
          await this.onBinaryFrame?.(await ev.data.arrayBuffer());
        }
      } catch (err) {
        console.error("WS message error:", err);
      }
    });

    ws.addEventListener("close", (ev) => {
      if (this.ws !== ws) return;
      this.ws = null;
      if (this.pingTimer) {
        clearInterval(this.pingTimer);
        this.pingTimer = null;
      }
      this.onDisconnect?.();
      if (this.stopped) return;
      if (ev.reason === "room_revoked") {
        this.onRevoked?.();
        return;
      }
      const jitter = Math.floor(Math.random() * 400);
      const delay = this.backoffMs + jitter;
      this.backoffMs = Math.min(30_000, this.backoffMs * 2);
      this.reconnectTimer = setTimeout(() => {
        if (!this.stopped) this.connect(this.auth);
      }, delay);
    });

    ws.addEventListener("error", () => {
      // Close event handles reconnect
    });
  }
}
