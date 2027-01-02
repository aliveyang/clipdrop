import {
  RE_DEVICE_ID,
  RE_ROOM_ID,
  constantTimeEqual,
  errorResponse,
  jsonResponse,
  parseBinaryChunkHeaders,
  sha256Hex,
  validateJsonEnvelope
} from "./protocol.mjs";

const STORAGE_AUTH_HASH = "authHash";
const STORAGE_PWA_AUTH_HASH = "pwaAuthHash";
const STORAGE_REVOKED = "revoked";
const STORAGE_LAST_ACTIVE = "lastActiveTs";
const STORAGE_BUCKETS = "rateBuckets";

/**
 * RoomDO manages a single ClipDrop room using Cloudflare Durable Objects
 * WebSocket Hibernation (`ctx.getWebSockets()` + `ws.serializeAttachment()`).
 * No plaintext or message queues are ever persisted.
 */
export class RoomDO {
  constructor(ctx, env) {
    this.ctx = ctx;
    this.env = env || {};
    /** @type {Map<string, { resolve: (ack: any) => void, pending: Set<string>, results: any[], timer: any }>} */
    this.pendingAcks = new Map();
    /** @type {{ text: { tokens: number, lastRefill: number }, chunk: { tokens: number, lastRefill: number } }} */
    this.buckets = {
      text: { tokens: this._num("TEXT_BURST", 15), lastRefill: Date.now() },
      chunk: { tokens: this._num("CHUNK_BURST", 60), lastRefill: Date.now() }
    };
    this._lastActiveSavedAt = 0;
    this._bucketsLoaded = false;
    this._bucketsSavedAt = 0;
  }

  async _ensureBucketsLoaded() {
    if (this._bucketsLoaded) return;
    this._bucketsLoaded = true;
    const saved = await this.ctx.storage.get(STORAGE_BUCKETS);
    if (!saved || typeof saved !== "object") return;
    for (const kind of ["text", "chunk"]) {
      const b = saved[kind];
      if (b && Number.isFinite(b.tokens) && Number.isFinite(b.lastRefill)) {
        this.buckets[kind] = { tokens: b.tokens, lastRefill: b.lastRefill };
      }
    }
  }

  async _persistBuckets(force = false) {
    const now = Date.now();
    if (!force && now - this._bucketsSavedAt < 30_000) return;
    this._bucketsSavedAt = now;
    await this.ctx.storage.put(STORAGE_BUCKETS, this.buckets);
  }

  _num(key, fallback) {
    const v = Number(this.env[key]);
    return Number.isFinite(v) && v > 0 ? v : fallback;
  }

  async _touchLastActive(force = false) {
    const now = Date.now();
    if (!force && now - this._lastActiveSavedAt < 60_000) return;
    this._lastActiveSavedAt = now;
    await this.ctx.storage.put(STORAGE_LAST_ACTIVE, now);
  }

  _consumeToken(kind) {
    const now = Date.now();
    const ratePerMin =
      kind === "chunk" ? this._num("CHUNK_RATE_PER_MIN", 600) : this._num("TEXT_RATE_PER_MIN", 30);
    const burst = kind === "chunk" ? this._num("CHUNK_BURST", 60) : this._num("TEXT_BURST", 15);
    const bucket = this.buckets[kind];
    const elapsedMin = Math.max(0, (now - bucket.lastRefill) / 60000);
    bucket.tokens = Math.min(burst, bucket.tokens + elapsedMin * ratePerMin);
    bucket.lastRefill = now;
    if (bucket.tokens < 1) {
      const retryAfterSec = Math.max(1, Math.ceil(((1 - bucket.tokens) / ratePerMin) * 60));
      return { ok: false, retryAfterSec };
    }
    bucket.tokens -= 1;
    return { ok: true, retryAfterSec: 0 };
  }

  async _getAuthHash() {
    return (await this.ctx.storage.get(STORAGE_AUTH_HASH)) || null;
  }

  async _getPwaAuthHash() {
    return (await this.ctx.storage.get(STORAGE_PWA_AUTH_HASH)) || null;
  }

  async _isRevoked() {
    return Boolean(await this.ctx.storage.get(STORAGE_REVOKED));
  }

  async _verifyToken(rawToken) {
    if (!rawToken || typeof rawToken !== "string" || rawToken.length < 16) return false;
    const storedHash = await this._getAuthHash();
    if (!storedHash) return false;
    const candidateHash = await sha256Hex(rawToken);
    return constantTimeEqual(candidateHash, storedHash);
  }

  async _verifyPwaToken(rawToken) {
    if (!rawToken || typeof rawToken !== "string" || rawToken.length < 16) return false;
    const storedHash = await this._getPwaAuthHash();
    if (!storedHash) return false;
    const candidateHash = await sha256Hex(rawToken);
    return constantTimeEqual(candidateHash, storedHash);
  }

  async _verifyAnyAuthToken(request) {
    const pcToken = request.headers.get("X-PC-Auth-Token") || "";
    if (pcToken && (await this._verifyToken(pcToken))) return true;
    const pwaToken = request.headers.get("X-PWA-Auth-Token") || "";
    if (pwaToken && (await this._verifyPwaToken(pwaToken))) return true;
    return false;
  }

  _extractPwaProtocolToken(request) {
    const raw = request.headers.get("Sec-WebSocket-Protocol") || "";
    const parts = raw
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
    let hasBaseProto = false;
    let token = "";
    for (const p of parts) {
      if (p === "clipdrop.v1") hasBaseProto = true;
      else if (p.startsWith("auth.") && p.length >= 21) token = p.slice(5);
    }
    return { hasBaseProto, token };
  }

  _activeSockets() {
    return this.ctx.getWebSockets();
  }

  async fetch(request) {
    const url = new URL(request.url);
    const pathname = url.pathname;

    if (request.method === "POST" && pathname === "/api/room/register") {
      return this._handleRegister(request);
    }
    if (request.method === "POST" && pathname === "/api/room/revoke") {
      return this._handleRevoke(request);
    }
    if (request.method === "GET" && pathname === "/ws/pc") {
      return this._handleWsUpgrade(request, url, "desktop");
    }
    if (request.method === "GET" && pathname === "/ws/pwa") {
      return this._handleWsUpgrade(request, url, "pwa");
    }
    if (request.method === "POST" && pathname === "/api/send") {
      return this._handleSend(request);
    }
    if (request.method === "GET" && pathname === "/api/room/status") {
      if (await this._isRevoked()) {
        return errorResponse("ROOM_NOT_FOUND", 404, "Room has been revoked");
      }
      if (!(await this._getAuthHash())) {
        return errorResponse("ROOM_NOT_FOUND", 404, "Room not found");
      }
      if (!(await this._verifyAnyAuthToken(request))) {
        return errorResponse("UNAUTHORIZED", 403, "Missing or invalid auth token");
      }
      const sockets = this._activeSockets();
      const devices = sockets.map((ws) => {
        const meta = ws.deserializeAttachment() || {};
        return {
          deviceId: meta.deviceId || "unknown",
          name: meta.name || (meta.kind === "pwa" ? "Phone" : "Desktop"),
          kind: meta.kind || "desktop",
          status: meta.status || "online"
        };
      });
      return jsonResponse({ ok: true, onlineCount: devices.length, devices });
    }
    return errorResponse("INVALID_ENVELOPE", 404, "Unknown room endpoint");
  }

  async _handleRegister(request) {
    const token = request.headers.get("X-PC-Auth-Token") || "";
    if (!token || token.length < 16) {
      return errorResponse("UNAUTHORIZED", 403, "Missing or invalid X-PC-Auth-Token");
    }
    let body;
    try {
      body = await request.json();
    } catch {
      return errorResponse("INVALID_ENVELOPE", 400, "Invalid JSON body");
    }
    if (!RE_ROOM_ID.test(body?.roomId || "") || !RE_DEVICE_ID.test(body?.deviceId || "")) {
      return errorResponse("INVALID_ENVELOPE", 400, "Invalid roomId or deviceId");
    }

    if (await this._isRevoked()) {
      return errorResponse("ROOM_NOT_FOUND", 404, "Room has been revoked");
    }

    const existingHash = await this._getAuthHash();
    const tokenHash = await sha256Hex(token);
    const rawPwaToken = typeof body.pwaAuthToken === "string" ? body.pwaAuthToken : "";
    const pwaTokenHash = rawPwaToken.length >= 16 ? await sha256Hex(rawPwaToken) : null;
    if (existingHash) {
      if (!constantTimeEqual(tokenHash, existingHash)) {
        return errorResponse("UNAUTHORIZED", 403, "Room already registered with a different token");
      }
      if (pwaTokenHash) {
        const existingPwaHash = await this._getPwaAuthHash();
        if (!existingPwaHash) {
          await this.ctx.storage.put(STORAGE_PWA_AUTH_HASH, pwaTokenHash);
        }
      }
      await this.ctx.storage.put(STORAGE_LAST_ACTIVE, Date.now());
      return jsonResponse({ ok: true, roomId: body.roomId, registered: false, reused: true });
    }

    await this.ctx.storage.put(STORAGE_AUTH_HASH, tokenHash);
    if (pwaTokenHash) {
      await this.ctx.storage.put(STORAGE_PWA_AUTH_HASH, pwaTokenHash);
    }
    await this.ctx.storage.put(STORAGE_REVOKED, false);
    await this.ctx.storage.put(STORAGE_LAST_ACTIVE, Date.now());
    return jsonResponse({ ok: true, roomId: body.roomId, registered: true, reused: false }, 201);
  }

  async _handleRevoke(request) {
    if (await this._isRevoked()) {
      return errorResponse("ROOM_NOT_FOUND", 404, "Room already revoked");
    }
    const token = request.headers.get("X-PC-Auth-Token") || "";
    if (!(await this._verifyToken(token))) {
      return errorResponse("UNAUTHORIZED", 403, "Invalid X-PC-Auth-Token");
    }

    await this.ctx.storage.put(STORAGE_REVOKED, true);
    const revokeFrame = JSON.stringify({
      v: 1,
      type: "status",
      status: "offline",
      code: "ROOM_NOT_FOUND",
      ts: Date.now()
    });
    for (const ws of this._activeSockets()) {
      try {
        ws.send(revokeFrame);
        ws.close(1000, "room_revoked");
      } catch {
        // Ignore already-closed sockets
      }
    }
    this._failAllPendingAcks("ROOM_NOT_FOUND");
    return jsonResponse({ ok: true, revoked: true });
  }

  async _handleWsUpgrade(request, url, kind = "desktop") {
    if (request.headers.get("Upgrade") !== "websocket") {
      return errorResponse("INVALID_ENVELOPE", 426, "Expected WebSocket upgrade");
    }
    if (await this._isRevoked()) {
      return errorResponse("ROOM_NOT_FOUND", 404, "Room has been revoked");
    }
    const roomId = url.searchParams.get("roomId") || "";
    const deviceId = url.searchParams.get("deviceId") || "";
    const defaultName = kind === "pwa" ? "手机网页端" : "Desktop";
    const name = (url.searchParams.get("name") || defaultName).slice(0, 64);
    if (!RE_ROOM_ID.test(roomId) || !RE_DEVICE_ID.test(deviceId)) {
      return errorResponse("INVALID_ENVELOPE", 400, "Invalid roomId or deviceId");
    }

    let responseHeaders;
    if (kind === "pwa") {
      const { hasBaseProto, token } = this._extractPwaProtocolToken(request);
      if (!hasBaseProto || !(await this._verifyPwaToken(token))) {
        return errorResponse("UNAUTHORIZED", 403, "Invalid PWA WebSocket auth token");
      }
      responseHeaders = { "Sec-WebSocket-Protocol": "clipdrop.v1" };
    } else {
      const token = request.headers.get("X-PC-Auth-Token") || "";
      if (!(await this._verifyToken(token))) {
        return errorResponse("UNAUTHORIZED", 403, "Invalid X-PC-Auth-Token");
      }
    }

    const maxDevices = this._num("MAX_DEVICES_PER_ROOM", 10);
    const existing = this._activeSockets();
    const sameDevice = existing.find((ws) => (ws.deserializeAttachment() || {}).deviceId === deviceId);
    if (!sameDevice && existing.length >= maxDevices) {
      return errorResponse("RATE_LIMITED", 429, `Room device limit (${maxDevices}) reached`);
    }
    if (sameDevice) {
      try {
        sameDevice.close(1000, "replaced_by_reconnect");
      } catch {
        // Ignore
      }
    }

    const pair = new WebSocketPair();
    const client = pair[0];
    const server = pair[1];
    this.ctx.acceptWebSocket(server);
    server.serializeAttachment({
      roomId,
      deviceId,
      name,
      kind,
      status: "online",
      connectedAt: Date.now()
    });
    await this.ctx.storage.put(STORAGE_LAST_ACTIVE, Date.now());
    return new Response(null, { status: 101, webSocket: client, headers: responseHeaders });
  }

  async _handleSend(request) {
    if (await this._isRevoked()) {
      return errorResponse("ROOM_NOT_FOUND", 404, "Room has been revoked");
    }
    if (!(await this._getAuthHash())) {
      return errorResponse("ROOM_NOT_FOUND", 404, "Room not found");
    }
    if (!(await this._verifyAnyAuthToken(request))) {
      return errorResponse("UNAUTHORIZED", 403, "Missing or invalid auth token");
    }

    const sockets = this._activeSockets();
    if (sockets.length === 0) {
      return errorResponse("DEVICE_OFFLINE", 409, "No online desktop clients in room");
    }

    const contentType = (request.headers.get("Content-Type") || "").toLowerCase();
    let msgId;
    let frameToSend;
    let isChunk = false;
    let senderDeviceId = "";
    let targetDeviceId = "";

    if (contentType.includes("application/octet-stream")) {
      const parsed = parseBinaryChunkHeaders(request.headers);
      if (parsed.error) {
        return errorResponse("INVALID_ENVELOPE", 400, parsed.error);
      }
      isChunk = true;
      senderDeviceId = request.headers.get("X-Sender-Device-Id") || parsed.meta.deviceId || "";
      targetDeviceId = parsed.meta.targetDeviceId || "";
      await this._ensureBucketsLoaded();
      const rl = this._consumeToken("chunk");
      await this._persistBuckets(!rl.ok);
      if (!rl.ok) {
        return errorResponse("RATE_LIMITED", 429, "Chunk rate limit exceeded", {
          "Retry-After": String(rl.retryAfterSec)
        });
      }
      const rawBuf = new Uint8Array(await request.arrayBuffer());
      const maxChunkBytes = this._num("MAX_CHUNK_BYTES", 1048592);
      if (rawBuf.byteLength < 16 || rawBuf.byteLength > maxChunkBytes) {
        return errorResponse("PAYLOAD_TOO_LARGE", 413, `Chunk size must be 16..${maxChunkBytes} bytes`);
      }
      // Forward binary chunk as JSON envelope metadata + raw ciphertext over WS
      const metaBytes = new TextEncoder().encode(JSON.stringify(parsed.meta));
      const frame = new Uint8Array(4 + metaBytes.byteLength + rawBuf.byteLength);
      new DataView(frame.buffer).setUint32(0, metaBytes.byteLength, false);
      frame.set(metaBytes, 4);
      frame.set(rawBuf, 4 + metaBytes.byteLength);
      msgId = parsed.meta.msgId;
      frameToSend = frame;
    } else {
      const rawText = await request.text();
      const maxTextBytes = this._num("MAX_TEXT_ENVELOPE_BYTES", 393216);
      if (rawText.length > maxTextBytes) {
        return errorResponse("PAYLOAD_TOO_LARGE", 413, `Envelope exceeds ${maxTextBytes} bytes`);
      }
      let env;
      try {
        env = JSON.parse(rawText);
      } catch {
        return errorResponse("INVALID_ENVELOPE", 400, "Invalid JSON payload");
      }
      const err = validateJsonEnvelope(env);
      if (err) return errorResponse("INVALID_ENVELOPE", 400, err);
      if (!["text", "file-offer", "file-accept", "file-cancel", "file-meta", "file-chunk"].includes(env.type)) {
        return errorResponse("INVALID_ENVELOPE", 400, "Only data envelopes are allowed on /api/send");
      }

      isChunk = env.type === "file-chunk";
      senderDeviceId = request.headers.get("X-Sender-Device-Id") || env.senderDeviceId || env.deviceId || "";
      targetDeviceId = env.targetDeviceId || "";
      await this._ensureBucketsLoaded();
      const rl = this._consumeToken(isChunk ? "chunk" : "text");
      await this._persistBuckets(!rl.ok);
      if (!rl.ok) {
        return errorResponse("RATE_LIMITED", 429, "Rate limit exceeded", {
          "Retry-After": String(rl.retryAfterSec)
        });
      }
      msgId = env.msgId;
      frameToSend = rawText;
    }

    await this._touchLastActive();

    if (this.pendingAcks.has(msgId)) {
      return errorResponse("REPLAY_OR_EXPIRED", 409, "Duplicate in-flight msgId");
    }

    const targets = [];
    for (const ws of sockets) {
      const meta = ws.deserializeAttachment() || {};
      const deviceId = meta.deviceId || "unknown";
      // Prevent loopback when a desktop client sends to other devices in the same room
      if (senderDeviceId && deviceId === senderDeviceId) {
        continue;
      }
      if (targetDeviceId && deviceId !== targetDeviceId) {
        continue;
      }
      try {
        ws.send(frameToSend);
        targets.push(deviceId);
      } catch {
        // Skip broken sockets
      }
    }

    if (targets.length === 0) {
      return errorResponse("DEVICE_OFFLINE", 409, "No reachable target desktop clients");
    }

    const ackTimeoutMs = isChunk
      ? this._num("CHUNK_ACK_TIMEOUT_MS", 15000)
      : this._num("ACK_TIMEOUT_MS", 8000);
    const acks = await this._waitForAcks(msgId, targets, ackTimeoutMs);
    const delivered = acks.filter((a) => a.status === "ok" || a.status === "locked").length;
    return jsonResponse({ ok: true, msgId, delivered, totalTargets: targets.length, acks });
  }

  _waitForAcks(msgId, targetDeviceIds, timeoutMs) {
    return new Promise((resolve) => {
      const pending = new Set(targetDeviceIds);
      const results = [];
      const entry = { resolve: null, pending, results, timer: null };
      const finish = () => {
        clearTimeout(entry.timer);
        if (this.pendingAcks.get(msgId) === entry) {
          this.pendingAcks.delete(msgId);
        }
        for (const id of pending) {
          results.push({ deviceId: id, status: "timeout", code: "ACK_TIMEOUT" });
        }
        resolve(results);
      };
      entry.resolve = finish;
      entry.timer = setTimeout(finish, timeoutMs);
      this.pendingAcks.set(msgId, entry);
    });
  }

  _failAllPendingAcks(code) {
    for (const [, entry] of this.pendingAcks.entries()) {
      clearTimeout(entry.timer);
      for (const id of entry.pending) {
        entry.results.push({ deviceId: id, status: "error", code });
      }
      entry.pending.clear();
      entry.resolve();
    }
    this.pendingAcks.clear();
  }

  async webSocketMessage(ws, message) {
    if (typeof message !== "string") return;
    let data;
    try {
      data = JSON.parse(message);
    } catch {
      return;
    }
    const meta = ws.deserializeAttachment() || {};
    if (data.type === "ping") {
      try {
        ws.send(JSON.stringify({ v: 1, type: "pong", roomId: meta.roomId, msgId: data.msgId || "pong", ts: Date.now() }));
      } catch {
        // Ignore
      }
      return;
    }
    if (data.type === "status" && (data.status === "online" || data.status === "locked")) {
      ws.serializeAttachment({ ...meta, status: data.status });
      return;
    }
    if (data.type === "ack" && data.msgId) {
      const entry = this.pendingAcks.get(data.msgId);
      if (!entry) return;
      const deviceId = meta.deviceId || data.deviceId || "unknown";
      if (entry.pending.has(deviceId)) {
        entry.pending.delete(deviceId);
        entry.results.push({
          deviceId,
          name: meta.name || "Desktop",
          status: data.status || "ok",
          code: data.code || null
        });
        if (entry.pending.size === 0) {
          entry.resolve();
        }
      }
    }
  }

  async webSocketClose(ws) {
    const meta = ws.deserializeAttachment() || {};
    const deviceId = meta.deviceId;
    if (!deviceId) return;
    for (const [, entry] of this.pendingAcks.entries()) {
      if (entry.pending.has(deviceId)) {
        entry.pending.delete(deviceId);
        entry.results.push({ deviceId, status: "offline", code: "DEVICE_OFFLINE" });
        if (entry.pending.size === 0) entry.resolve();
      }
    }
    // Notify remaining peers if this device is no longer connected on any other socket
    const stillConnected = this._activeSockets().some(
      (other) => other !== ws && (other.deserializeAttachment() || {}).deviceId === deviceId
    );
    if (!stillConnected && meta.roomId) {
      const offlineFrame = JSON.stringify({
        v: 1,
        type: "peer-offline",
        roomId: meta.roomId,
        msgId: `offline-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`,
        deviceId,
        ts: Date.now()
      });
      for (const other of this._activeSockets()) {
        if (other === ws) continue;
        try {
          other.send(offlineFrame);
        } catch {
          // Ignore broken sockets
        }
      }
    }
  }

  async webSocketError(ws) {
    await this.webSocketClose(ws);
  }
}
