import {
  base64UrlToBytes,
  chooseChunkSize,
  decodeBinaryWsFrame,
  decodeUtf8,
  decryptBytes,
  encryptBytes,
  encryptJson,
  importRoomKey,
  parsePairingUrl,
  randomId,
  sha256Hex
} from "./crypto.js";
import {
  clearPairing,
  enqueueOfflineText,
  listOfflineQueue,
  loadPairing,
  removeOfflineItem,
  savePairing
} from "./storage.js";

const $ = (id) => document.getElementById(id);

const MAX_FILE_BYTES = 200 * 1024 * 1024;
const WARN_MEMORY_BYTES = 50 * 1024 * 1024;
const OFFER_TTL_MS = 5 * 60 * 1000;
const REPLAY_WINDOW_MS = 5 * 60 * 1000;

const state = {
  roomId: null,
  cryptoKey: null,
  pwaAuthToken: null,
  deviceId: null,
  deviceName: "手机网页端",
  wakeLock: null,
  busy: false,
  statusTimer: null,
  uiTickTimer: null,
  ws: null,
  wsPingTimer: null,
  wsReconnectTimer: null,
  wsBackoffMs: 1000,
  wsStopped: false,
  seenMsgIds: new Map(),
  incomingOffers: new Map(),
  outgoingOffers: new Map(),
  acceptedFiles: new Set(),
  incomingTransfers: new Map(),
  receivedTexts: []
};

function friendlyError(codeOrMsg) {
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

function isStandalone() {
  return (
    window.matchMedia?.("(display-mode: standalone)").matches ||
    window.navigator.standalone === true
  );
}

function formatBytes(n) {
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  if (n >= 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${n || 0} B`;
}

function formatRemain(expiresAt) {
  const sec = Math.max(0, Math.ceil((expiresAt - Date.now()) / 1000));
  const m = Math.floor(sec / 60);
  const s = sec % 60;
  return `${m}:${String(s).padStart(2, "0")}`;
}

function detectDeviceName() {
  const ua = navigator.userAgent || "";
  if (/iPhone/i.test(ua)) return "iPhone";
  if (/iPad/i.test(ua)) return "iPad";
  if (/Android/i.test(ua)) return "Android 手机";
  return "网页端";
}

function setStatus(kind, text) {
  const dot = $("statusDot");
  dot.className = `dot ${kind}`;
  $("statusText").textContent = text;
}

function setFeedback(text, kind = "") {
  const el = $("feedback");
  el.className = `feedback ${kind}`;
  el.textContent = text;
}

async function acquireWakeLock() {
  try {
    if ("wakeLock" in navigator && !state.wakeLock) {
      state.wakeLock = await navigator.wakeLock.request("screen");
    }
  } catch {
    // Non-fatal
  }
}

async function releaseWakeLockIfIdle() {
  const hasActiveOut = [...state.outgoingOffers.values()].some((o) => o.activeTransfers > 0);
  const hasActiveIn = state.incomingTransfers.size > 0;
  if (hasActiveOut || hasActiveIn) return;
  try {
    if (state.wakeLock) {
      await state.wakeLock.release();
      state.wakeLock = null;
    }
  } catch {
    // Ignore
  }
}

function checkReplay(msgId, ts) {
  const now = Date.now();
  if (Math.abs(now - ts) > REPLAY_WINDOW_MS) return false;
  for (const [id, seenAt] of state.seenMsgIds.entries()) {
    if (now - seenAt > REPLAY_WINDOW_MS) state.seenMsgIds.delete(id);
  }
  if (state.seenMsgIds.has(msgId)) return false;
  state.seenMsgIds.set(msgId, now);
  return true;
}

async function updateQueueBadge() {
  const items = await listOfflineQueue();
  $("queueCount").textContent = String(items.length);
  $("retryQueueBtn").classList.toggle("hidden", items.length === 0);
}

async function refreshRoomStatus() {
  if (!state.roomId) return;
  try {
    const res = await fetch(`/api/room/status?roomId=${encodeURIComponent(state.roomId)}`);
    if (!res.ok) return;
    const data = await res.json();
    const devices = data.devices || [];
    const peers = devices.filter((d) => d.deviceId !== state.deviceId);

    // Update target device selector
    const sel = $("targetSelect");
    const prev = sel.value;
    sel.innerHTML = `<option value="">同房间全部其他设备</option>`;
    for (const p of peers) {
      const opt = document.createElement("option");
      opt.value = p.deviceId;
      const icon = p.kind === "pwa" ? "📱 " : "💻 ";
      opt.textContent = `${icon}${p.name}${p.status === "locked" ? " (锁屏)" : ""}`;
      sel.appendChild(opt);
    }
    sel.value = prev;

    const wsConnected = state.ws && state.ws.readyState === WebSocket.OPEN;
    if (peers.length === 0) {
      setStatus(wsConnected ? "warn" : "warn", wsConnected ? "仅本机在线" : "未检测到其他设备");
      $("deviceInfo").textContent = "等待其他电脑或设备上线…";
      return;
    }
    const anyLocked = peers.some((d) => d.status === "locked");
    if (anyLocked) {
      setStatus("locked", "目标电脑锁屏");
    } else {
      setStatus(wsConnected ? "ok" : "relay", `双向加密在线 · ${peers.length} 台对端`);
    }
    const names = peers.map((d) => d.name).join("、");
    $("deviceInfo").textContent = `同房间设备：${names}`;
  } catch {
    setStatus("warn", "网络不可达");
  }
}

function sendWsJson(obj) {
  if (state.ws && state.ws.readyState === WebSocket.OPEN) {
    state.ws.send(JSON.stringify(obj));
  }
}

function sendAck(msgId, status = "ok", code = "") {
  sendWsJson({
    v: 1,
    type: "ack",
    roomId: state.roomId,
    msgId,
    ts: Date.now(),
    deviceId: state.deviceId,
    status,
    ...(code ? { code } : {})
  });
}

function closeWs() {
  state.wsStopped = true;
  if (state.wsPingTimer) {
    clearInterval(state.wsPingTimer);
    state.wsPingTimer = null;
  }
  if (state.wsReconnectTimer) {
    clearTimeout(state.wsReconnectTimer);
    state.wsReconnectTimer = null;
  }
  if (state.ws) {
    try {
      state.ws.close(1000, "client_reset");
    } catch {
      // Ignore
    }
    state.ws = null;
  }
}

function abortAllOutgoingOnDisconnect() {
  for (const st of state.outgoingOffers.values()) {
    st.cancelled = true;
    for (const ctrl of st.controllers.values()) {
      ctrl.abort();
    }
    st.controllers.clear();
  }
  renderOutgoingOffers();
}

function abortAllIncomingOnDisconnect() {
  let changed = false;
  for (const [id, o] of state.incomingOffers.entries()) {
    if (o.status === "receiving") {
      o.status = "cancelled";
      o.error = "网络连接中断，传输已中止";
      state.acceptedFiles.delete(id);
      changed = true;
    }
  }
  if (state.incomingTransfers.size > 0) {
    for (const tr of state.incomingTransfers.values()) {
      if (tr?.chunks) tr.chunks.length = 0;
    }
    state.incomingTransfers.clear();
    changed = true;
  }
  if (changed) {
    renderIncomingOffers();
    releaseWakeLockIfIdle();
  }
}

function connectWs() {
  if (!state.roomId || !state.pwaAuthToken || !state.deviceId) return;
  closeWs();
  state.wsStopped = false;

  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  const qs = new URLSearchParams({
    roomId: state.roomId,
    deviceId: state.deviceId,
    name: state.deviceName
  });
  const wsUrl = `${proto}//${location.host}/ws/pwa?${qs.toString()}`;
  const ws = new WebSocket(wsUrl, ["clipdrop.v1", `auth.${state.pwaAuthToken}`]);
  ws.binaryType = "arraybuffer";
  state.ws = ws;

  ws.addEventListener("open", () => {
    state.wsBackoffMs = 1000;
    refreshRoomStatus();
    if (state.wsPingTimer) clearInterval(state.wsPingTimer);
    state.wsPingTimer = setInterval(() => {
      sendWsJson({ v: 1, type: "ping", roomId: state.roomId, msgId: "ping", ts: Date.now() });
    }, 25000);
  });

  ws.addEventListener("message", async (ev) => {
    try {
      if (typeof ev.data === "string") {
        await handleWsTextFrame(ev.data);
      } else if (ev.data instanceof ArrayBuffer) {
        await handleWsBinaryFrame(ev.data);
      } else if (ev.data instanceof Blob) {
        await handleWsBinaryFrame(await ev.data.arrayBuffer());
      }
    } catch (err) {
      console.error("WS message error:", err);
    }
  });

  ws.addEventListener("close", (ev) => {
    if (state.ws === ws) state.ws = null;
    if (state.wsPingTimer) {
      clearInterval(state.wsPingTimer);
      state.wsPingTimer = null;
    }
    abortAllOutgoingOnDisconnect();
    abortAllIncomingOnDisconnect();
    if (state.wsStopped) return;
    if (ev.reason === "room_revoked") {
      setStatus("warn", "房间已失效，请重新扫码");
      return;
    }
    const delay = state.wsBackoffMs;
    state.wsBackoffMs = Math.min(30000, state.wsBackoffMs * 2);
    state.wsReconnectTimer = setTimeout(() => {
      if (!state.wsStopped) connectWs();
    }, delay);
  });

  ws.addEventListener("error", () => {
    // Close event handles reconnect
  });
}

async function handleWsTextFrame(rawText) {
  let env;
  try {
    env = JSON.parse(rawText);
  } catch {
    return;
  }
  if (env.type === "pong" || env.type === "status") return;
  if (env.type === "peer-offline") {
    if (env.deviceId) handlePeerOffline(env.deviceId);
    return;
  }
  if (env.roomId !== state.roomId) {
    sendAck(env.msgId, "error", "INVALID_ENVELOPE");
    return;
  }
  if (!checkReplay(env.msgId, env.ts)) {
    sendAck(env.msgId, "error", "REPLAY_OR_EXPIRED");
    return;
  }

  let plainBytes;
  try {
    plainBytes = await decryptBytes(
      state.cryptoKey,
      base64UrlToBytes(env.iv),
      base64UrlToBytes(env.ciphertext),
      {
        roomId: env.roomId,
        msgType: env.type,
        msgId: env.msgId,
        fileId: env.fileId || "-",
        chunkIndex: env.chunkIndex || 0,
        ts: env.ts
      }
    );
  } catch {
    sendAck(env.msgId, "error", "DECRYPT_FAILED");
    return;
  }

  if (env.type === "text") {
    const pt = JSON.parse(decodeUtf8(plainBytes));
    state.receivedTexts.unshift({
      id: env.msgId,
      text: pt.text || "",
      ts: pt.createdTs || Date.now()
    });
    if (state.receivedTexts.length > 20) state.receivedTexts.length = 20;
    renderReceivedTexts();
    sendAck(env.msgId, "ok");
    return;
  }

  if (env.type === "file-offer") {
    const offer = JSON.parse(decodeUtf8(plainBytes));
    state.incomingOffers.set(offer.fileId, {
      ...offer,
      senderDeviceId: offer.senderDeviceId || env.deviceId || "",
      expiresAt: offer.expiresAt || Date.now() + OFFER_TTL_MS,
      status: "pending",
      receivedChunks: 0,
      error: ""
    });
    renderIncomingOffers();
    sendAck(env.msgId, "ok");
    return;
  }

  if (env.type === "file-accept") {
    const acc = JSON.parse(decodeUtf8(plainBytes));
    const receiverId = acc.receiverDeviceId || env.deviceId || "";
    const st = state.outgoingOffers.get(acc.fileId);
    if (!st || st.cancelled) {
      sendAck(env.msgId, "error", "OFFER_CANCELLED");
      return;
    }
    if (Date.now() > st.meta.expiresAt) {
      sendAck(env.msgId, "error", "OFFER_EXPIRED");
      return;
    }
    if (!receiverId) {
      sendAck(env.msgId, "error", "INVALID_ENVELOPE");
      return;
    }
    sendAck(env.msgId, "ok");
    streamOfferToPeer(st, receiverId);
    return;
  }

  if (env.type === "file-cancel") {
    const cancelMsg = JSON.parse(decodeUtf8(plainBytes));
    handleIncomingCancel(cancelMsg.fileId, "发送端已取消分享");
    sendAck(env.msgId, "ok");
    return;
  }

  if (env.type === "file-meta") {
    const meta = JSON.parse(decodeUtf8(plainBytes));
    if (!state.acceptedFiles.has(meta.fileId)) {
      sendAck(env.msgId, "error", "NOT_ACCEPTED");
      return;
    }
    if (meta.size > MAX_FILE_BYTES) {
      sendAck(env.msgId, "error", "PAYLOAD_TOO_LARGE");
      return;
    }
    state.incomingTransfers.set(meta.fileId, {
      meta,
      chunks: new Array(meta.totalChunks),
      receivedCount: 0
    });
    sendAck(env.msgId, "ok");
    return;
  }

  if (env.type === "file-chunk") {
    await processDecryptedChunk(env, plainBytes);
  }
}

async function handleWsBinaryFrame(arrayBuffer) {
  let meta, ciphertext;
  try {
    ({ meta, ciphertext } = decodeBinaryWsFrame(arrayBuffer));
  } catch {
    return;
  }
  if (meta.roomId !== state.roomId) {
    sendAck(meta.msgId, "error", "INVALID_ENVELOPE");
    return;
  }
  if (!checkReplay(meta.msgId, meta.ts)) {
    sendAck(meta.msgId, "error", "REPLAY_OR_EXPIRED");
    return;
  }
  let plainBytes;
  try {
    plainBytes = await decryptBytes(state.cryptoKey, base64UrlToBytes(meta.iv), ciphertext, {
      roomId: meta.roomId,
      msgType: meta.type,
      msgId: meta.msgId,
      fileId: meta.fileId,
      chunkIndex: meta.chunkIndex,
      ts: meta.ts
    });
  } catch {
    sendAck(meta.msgId, "error", "DECRYPT_FAILED");
    return;
  }
  await processDecryptedChunk(meta, plainBytes);
}

async function processDecryptedChunk(env, plainBytes) {
  if (!state.acceptedFiles.has(env.fileId)) {
    sendAck(env.msgId, "error", "NOT_ACCEPTED");
    return;
  }
  const tr = state.incomingTransfers.get(env.fileId);
  if (!tr || env.chunkIndex < 0 || env.chunkIndex >= tr.meta.totalChunks) {
    sendAck(env.msgId, "error", "INVALID_ENVELOPE");
    return;
  }
  if (!tr.chunks[env.chunkIndex]) {
    tr.chunks[env.chunkIndex] = plainBytes;
    tr.receivedCount += 1;
  }

  const offer = state.incomingOffers.get(env.fileId);
  if (offer) {
    offer.receivedChunks = tr.receivedCount;
  }

  if (tr.receivedCount < tr.meta.totalChunks) {
    renderIncomingOffers();
    sendAck(env.msgId, "ok");
    return;
  }

  // Assemble & verify SHA-256
  state.incomingTransfers.delete(env.fileId);
  state.acceptedFiles.delete(env.fileId);

  try {
    const totalSize = tr.chunks.reduce((acc, c) => acc + c.byteLength, 0);
    if (totalSize !== tr.meta.size) {
      throw new Error("文件大小校验失败");
    }
    const blob = new Blob(tr.chunks, { type: tr.meta.mime || "application/octet-stream" });
    const fullBuf = await blob.arrayBuffer();
    const actualSha = await sha256Hex(fullBuf);
    if (tr.meta.sha256 && actualSha.toLowerCase() !== tr.meta.sha256.toLowerCase()) {
      throw new Error("SHA-256 校验不匹配");
    }

    // Trigger browser file download
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = tr.meta.name || "download.bin";
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 10000);

    if (offer) {
      offer.status = "done";
      offer.receivedChunks = tr.meta.totalChunks;
    }
    setFeedback(`已接收并开始保存：${tr.meta.name}`, "ok");
    sendAck(env.msgId, "ok");
  } catch (err) {
    if (offer) {
      offer.status = "cancelled";
      offer.error = err.message || "文件校验失败";
    }
    sendAck(env.msgId, "error", "INVALID_ENVELOPE");
  } finally {
    tr.chunks.length = 0;
    renderIncomingOffers();
    await releaseWakeLockIfIdle();
  }
}

function handleIncomingCancel(fileId, reason) {
  state.acceptedFiles.delete(fileId);
  state.incomingTransfers.delete(fileId);
  const o = state.incomingOffers.get(fileId);
  if (o && o.status !== "done") {
    o.status = "cancelled";
    o.error = reason;
  }
  renderIncomingOffers();
  releaseWakeLockIfIdle();
}

function handlePeerOffline(deviceId) {
  let changed = false;
  for (const [id, o] of state.incomingOffers.entries()) {
    if (o.senderDeviceId === deviceId && o.status !== "done") {
      o.status = "cancelled";
      o.error = "发送端已离线";
      state.acceptedFiles.delete(id);
      state.incomingTransfers.delete(id);
      changed = true;
    }
  }
  if (changed) {
    renderIncomingOffers();
    releaseWakeLockIfIdle();
  }
}

async function acceptIncomingOffer(fileId) {
  const offer = state.incomingOffers.get(fileId);
  if (!offer || offer.status !== "pending") return;
  if (Date.now() > offer.expiresAt) {
    offer.status = "expired";
    renderIncomingOffers();
    return;
  }
  if (offer.size > MAX_FILE_BYTES) {
    setFeedback("文件超过 200 MB 上限，无法接收", "error");
    return;
  }
  if (offer.size > WARN_MEMORY_BYTES) {
    const ok = window.confirm(
      `该文件大小约 ${formatBytes(offer.size)}，超过 50 MB。手机浏览器需在内存中拼装文件，可能占用较多内存甚至导致页面重启，是否继续接收？`
    );
    if (!ok) return;
  }

  offer.status = "receiving";
  offer.receivedChunks = 0;
  offer.error = "";
  state.acceptedFiles.add(fileId);
  renderIncomingOffers();
  await acquireWakeLock();

  try {
    const msgId = randomId(12);
    const ts = Date.now();
    const enc = await encryptJson(
      state.cryptoKey,
      {
        fileId,
        receiverDeviceId: state.deviceId,
        receiverName: state.deviceName
      },
      {
        roomId: state.roomId,
        msgType: "file-accept",
        msgId,
        fileId,
        chunkIndex: 0,
        ts
      }
    );
    const res = await fetch("/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        v: 1,
        type: "file-accept",
        roomId: state.roomId,
        msgId,
        fileId,
        deviceId: state.deviceId,
        targetDeviceId: offer.senderDeviceId,
        ts,
        iv: enc.ivBase64url,
        ciphertext: enc.ciphertextBase64url
      })
    });
    if (!res.ok) {
      const e = await res.json().catch(() => ({}));
      throw new Error(friendlyError(e.code || `HTTP ${res.status}`));
    }
    const out = await res.json();
    if (!out.delivered || out.delivered < 1) {
      const code = (out.acks && out.acks[0] && out.acks[0].code) || "ACK_TIMEOUT";
      throw new Error(friendlyError(code));
    }
  } catch (err) {
    state.acceptedFiles.delete(fileId);
    if (offer.status === "receiving") {
      offer.status = "pending";
      offer.error = err.message;
    }
    setFeedback(`请求接收失败：${err.message}`, "error");
    renderIncomingOffers();
    await releaseWakeLockIfIdle();
  }
}

function dismissIncomingOffer(fileId) {
  state.incomingOffers.delete(fileId);
  state.acceptedFiles.delete(fileId);
  state.incomingTransfers.delete(fileId);
  renderIncomingOffers();
  releaseWakeLockIfIdle();
}

async function cancelOutgoingOffer(fileId) {
  const st = state.outgoingOffers.get(fileId);
  if (!st) return;
  st.cancelled = true;
  for (const ctrl of st.controllers.values()) {
    ctrl.abort();
  }
  st.controllers.clear();
  renderOutgoingOffers();

  try {
    const msgId = randomId(12);
    const ts = Date.now();
    const enc = await encryptJson(
      state.cryptoKey,
      { fileId, reason: "cancelled" },
      {
        roomId: state.roomId,
        msgType: "file-cancel",
        msgId,
        fileId,
        chunkIndex: 0,
        ts
      }
    );
    await fetch("/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        v: 1,
        type: "file-cancel",
        roomId: state.roomId,
        msgId,
        fileId,
        deviceId: state.deviceId,
        ...(st.targetDeviceId ? { targetDeviceId: st.targetDeviceId } : {}),
        ts,
        iv: enc.ivBase64url,
        ciphertext: enc.ciphertextBase64url
      })
    });
  } catch {
    // Best-effort cancel notification
  }
  await releaseWakeLockIfIdle();
}

async function streamOfferToPeer(st, receiverDeviceId) {
  const key = `${receiverDeviceId}:${randomId(4)}`;
  const controller = new AbortController();
  st.controllers.set(key, controller);
  st.activeTransfers += 1;
  renderOutgoingOffers();
  await acquireWakeLock();

  const progressWrap = $("progressWrap");
  const progressFill = $("progressFill");
  const progressText = $("progressText");
  progressWrap.classList.remove("hidden");

  try {
    const { meta, file } = st;
    // 1. Send encrypted file-meta targeted to this receiver
    const metaMsgId = randomId(12);
    const metaTs = Date.now();
    const metaEnc = await encryptJson(
      state.cryptoKey,
      {
        fileId: meta.fileId,
        name: meta.name,
        mime: meta.mime,
        size: meta.size,
        chunkSize: meta.chunkSize,
        totalChunks: meta.totalChunks,
        sha256: meta.sha256,
        createdTs: meta.createdTs
      },
      {
        roomId: state.roomId,
        msgType: "file-meta",
        msgId: metaMsgId,
        fileId: meta.fileId,
        chunkIndex: 0,
        ts: metaTs
      }
    );
    const metaRes = await fetch("/api/send", {
      method: "POST",
      signal: controller.signal,
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        v: 1,
        type: "file-meta",
        roomId: state.roomId,
        msgId: metaMsgId,
        fileId: meta.fileId,
        deviceId: state.deviceId,
        targetDeviceId: receiverDeviceId,
        ts: metaTs,
        iv: metaEnc.ivBase64url,
        ciphertext: metaEnc.ciphertextBase64url
      })
    });
    if (!metaRes.ok) {
      const e = await metaRes.json().catch(() => ({}));
      throw new Error(friendlyError(e.code || `meta HTTP ${metaRes.status}`));
    }
    const metaOut = await metaRes.json();
    if (!metaOut.delivered || metaOut.delivered < 1) {
      const code = (metaOut.acks && metaOut.acks[0] && metaOut.acks[0].code) || "ACK_TIMEOUT";
      throw new Error(friendlyError(code));
    }

    // 2. Stream chunks with concurrency = 2
    let completed = 0;
    const queue = Array.from({ length: meta.totalChunks }, (_, i) => i);

    async function sendChunk(idx) {
      const start = idx * meta.chunkSize;
      const end = Math.min(file.size, start + meta.chunkSize);
      const slice = new Uint8Array(await file.slice(start, end).arrayBuffer());
      let lastErr;
      for (let attempt = 0; attempt < 3; attempt++) {
        if (controller.signal.aborted) throw new DOMException("Aborted", "AbortError");
        const msgId = randomId(12);
        const ts = Date.now();
        const encChunk = await encryptBytes(state.cryptoKey, slice, {
          roomId: state.roomId,
          msgType: "file-chunk",
          msgId,
          fileId: meta.fileId,
          chunkIndex: idx,
          ts
        });
        try {
          const res = await fetch("/api/send", {
            method: "POST",
            signal: controller.signal,
            headers: {
              "Content-Type": "application/octet-stream",
              "X-Envelope-Version": "1",
              "X-Msg-Type": "file-chunk",
              "X-Room-Id": state.roomId,
              "X-Msg-Id": msgId,
              "X-File-Id": meta.fileId,
              "X-Chunk-Index": String(idx),
              "X-Total-Chunks": String(meta.totalChunks),
              "X-Ts": String(ts),
              "X-IV": encChunk.ivBase64url,
              "X-Device-Id": state.deviceId,
              "X-Target-Device-Id": receiverDeviceId
            },
            body: encChunk.ciphertext
          });
          if (!res.ok) {
            const e = await res.json().catch(() => ({}));
            throw new Error(friendlyError(e.code || `分块 ${idx + 1} 失败 (HTTP ${res.status})`));
          }
          const out = await res.json();
          if (!out.delivered || out.delivered < 1) {
            const code = (out.acks && out.acks[0] && out.acks[0].code) || "ACK_TIMEOUT";
            throw new Error(friendlyError(code));
          }
          return;
        } catch (err) {
          if (controller.signal.aborted) throw err;
          lastErr = err;
          if (attempt < 2) await new Promise((r) => setTimeout(r, 400 * (attempt + 1)));
        }
      }
      throw lastErr;
    }

    async function worker() {
      while (!controller.signal.aborted && queue.length > 0) {
        const idx = queue.shift();
        await sendChunk(idx);
        completed += 1;
        const pct = Math.round((completed / meta.totalChunks) * 100);
        progressFill.style.width = `${pct}%`;
        progressText.textContent = `发送 ${meta.name}：${completed}/${meta.totalChunks} (${pct}%)`;
      }
    }

    const settled = await Promise.allSettled([worker(), worker()]);
    const failed = settled.find((r) => r.status === "rejected");
    if (failed) throw failed.reason;

    st.completedCount += 1;
    setFeedback(`已完成向对方传输：${meta.name}`, "ok");
  } catch (err) {
    if (err?.name !== "AbortError") {
      setFeedback(`文件传输失败：${err.message}`, "error");
    }
  } finally {
    st.controllers.delete(key);
    st.activeTransfers = Math.max(0, st.activeTransfers - 1);
    renderOutgoingOffers();
    setTimeout(() => {
      const anyActive = [...state.outgoingOffers.values()].some((o) => o.activeTransfers > 0);
      if (!anyActive) progressWrap.classList.add("hidden");
    }, 2000);
    await releaseWakeLockIfIdle();
  }
}

function renderIncomingOffers() {
  const card = $("incomingOffersCard");
  const ul = $("incomingOffersList");
  const items = [...state.incomingOffers.values()].sort((a, b) => (b.createdTs || 0) - (a.createdTs || 0));
  if (!items.length) {
    card.classList.add("hidden");
    ul.innerHTML = "";
    return;
  }
  card.classList.remove("hidden");
  ul.innerHTML = "";
  const now = Date.now();
  for (const o of items) {
    if (o.status === "pending" && now > o.expiresAt) o.status = "expired";
    const li = document.createElement("li");
    li.className = "item-row";

    let metaText = "";
    if (o.status === "pending") {
      metaText = `来自 ${o.senderName || "其他设备"} · ${formatBytes(o.size)} · 剩余 ${formatRemain(o.expiresAt)}`;
    } else if (o.status === "receiving") {
      const pct = o.totalChunks > 0 ? Math.min(100, Math.round((o.receivedChunks / o.totalChunks) * 100)) : 0;
      metaText = `正在接收 ${pct}% (${o.receivedChunks}/${o.totalChunks}) · ${formatBytes(o.size)}`;
    } else if (o.status === "done") {
      metaText = `已接收完成 · ${formatBytes(o.size)}`;
    } else if (o.status === "expired") {
      metaText = `已过期 · ${formatBytes(o.size)}`;
    } else {
      metaText = `${o.error || "已取消"} · ${formatBytes(o.size)}`;
    }

    const info = document.createElement("div");
    info.className = "item-info";
    const title = document.createElement("div");
    title.className = "item-title";
    title.textContent = o.name;
    title.title = o.name;
    const meta = document.createElement("div");
    meta.className = "item-meta";
    meta.textContent = metaText;
    info.appendChild(title);
    info.appendChild(meta);

    const actions = document.createElement("div");
    actions.className = "item-actions";
    if (o.status === "pending") {
      const acceptBtn = document.createElement("button");
      acceptBtn.className = "btn primary sm";
      acceptBtn.type = "button";
      acceptBtn.textContent = "接收";
      acceptBtn.addEventListener("click", () => acceptIncomingOffer(o.fileId));
      actions.appendChild(acceptBtn);
    }
    const dismissBtn = document.createElement("button");
    dismissBtn.className = "btn secondary sm";
    dismissBtn.type = "button";
    dismissBtn.textContent = o.status === "pending" ? "忽略" : "关闭";
    dismissBtn.addEventListener("click", () => dismissIncomingOffer(o.fileId));
    actions.appendChild(dismissBtn);

    li.appendChild(info);
    li.appendChild(actions);
    ul.appendChild(li);
  }
}

function renderOutgoingOffers() {
  const card = $("outgoingOffersCard");
  const ul = $("outgoingOffersList");
  const now = Date.now();
  const visible = [...state.outgoingOffers.values()]
    .filter((st) => (!st.cancelled && now <= st.meta.expiresAt) || st.activeTransfers > 0)
    .sort((a, b) => b.meta.createdTs - a.meta.createdTs);
  if (!visible.length) {
    card.classList.add("hidden");
    ul.innerHTML = "";
    return;
  }
  card.classList.remove("hidden");
  ul.innerHTML = "";
  for (const st of visible) {
    const li = document.createElement("li");
    li.className = "item-row";
    const active = !st.cancelled && now <= st.meta.expiresAt;
    const metaText = active
      ? `${formatBytes(st.meta.size)} · 剩余 ${formatRemain(st.meta.expiresAt)} · 传输中 ${st.activeTransfers} / 已领 ${st.completedCount}`
      : `${formatBytes(st.meta.size)} · 已过期（进行中 ${st.activeTransfers}）`;

    const info = document.createElement("div");
    info.className = "item-info";
    const title = document.createElement("div");
    title.className = "item-title";
    title.textContent = st.meta.name;
    title.title = st.meta.name;
    const meta = document.createElement("div");
    meta.className = "item-meta";
    meta.textContent = metaText;
    info.appendChild(title);
    info.appendChild(meta);

    const actions = document.createElement("div");
    actions.className = "item-actions";
    const cancelBtn = document.createElement("button");
    cancelBtn.className = "btn danger-outline sm";
    cancelBtn.type = "button";
    cancelBtn.textContent = "取消分享";
    cancelBtn.addEventListener("click", () => cancelOutgoingOffer(st.meta.fileId));
    actions.appendChild(cancelBtn);

    li.appendChild(info);
    li.appendChild(actions);
    ul.appendChild(li);
  }
}

function renderReceivedTexts() {
  const card = $("receivedTextsCard");
  const ul = $("receivedTextsList");
  if (!state.receivedTexts.length) {
    card.classList.add("hidden");
    ul.innerHTML = "";
    return;
  }
  card.classList.remove("hidden");
  ul.innerHTML = "";
  for (const item of state.receivedTexts) {
    const li = document.createElement("li");
    li.className = "item-row";

    const info = document.createElement("div");
    info.className = "item-info";
    const body = document.createElement("div");
    body.className = "item-text";
    body.textContent = item.text;
    const meta = document.createElement("div");
    meta.className = "item-meta";
    meta.textContent = new Date(item.ts).toLocaleTimeString();
    info.appendChild(body);
    info.appendChild(meta);

    const actions = document.createElement("div");
    actions.className = "item-actions";
    const copyBtn = document.createElement("button");
    copyBtn.className = "btn secondary sm";
    copyBtn.type = "button";
    copyBtn.textContent = "复制";
    copyBtn.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(item.text);
        setFeedback("已复制到手机剪贴板", "ok");
      } catch {
        setFeedback("浏览器未允许写入剪贴板，请长按文本复制", "error");
      }
    });
    actions.appendChild(copyBtn);

    li.appendChild(info);
    li.appendChild(actions);
    ul.appendChild(li);
  }
}

async function tryBindFromPairingUrl(rawUrl) {
  const parsed = parsePairingUrl(rawUrl);
  if (!parsed) {
    throw new Error("配对链接格式无效，需要包含 /r/<roomId>#<43位密钥>.<鉴权令牌>，请重新扫描电脑二维码");
  }
  const cryptoKey = await importRoomKey(parsed.keyBase64url, { extractable: false });
  const deviceId = state.deviceId || `pwa-${randomId(12)}`;
  const deviceName = detectDeviceName();
  await savePairing({
    roomId: parsed.roomId,
    cryptoKey,
    pwaAuthToken: parsed.pwaAuthToken,
    deviceId,
    deviceName
  });
  state.roomId = parsed.roomId;
  state.cryptoKey = cryptoKey;
  state.pwaAuthToken = parsed.pwaAuthToken;
  state.deviceId = deviceId;
  state.deviceName = deviceName;
}

async function initPairing() {
  let autoBindError = "";
  const fromUrl = parsePairingUrl(window.location.href);
  if (fromUrl) {
    try {
      await tryBindFromPairingUrl(window.location.href);
      window.history.replaceState(null, "", `/r/${fromUrl.roomId}`);
    } catch (err) {
      console.error("Failed to persist pairing key:", err);
      autoBindError = err?.message || String(err);
    }
  } else if (window.location.hash && window.location.hash.length > 1) {
    autoBindError = "链接中的配对参数格式不匹配或路径已丢失，请复制完整配对链接手动绑定";
  }

  if (!state.cryptoKey || !state.pwaAuthToken) {
    const saved = await loadPairing();
    if (saved && saved.roomId && saved.cryptoKey && saved.pwaAuthToken) {
      state.roomId = saved.roomId;
      state.cryptoKey = saved.cryptoKey;
      state.pwaAuthToken = saved.pwaAuthToken;
      state.deviceId = saved.deviceId || `pwa-${randomId(12)}`;
      state.deviceName = saved.deviceName || detectDeviceName();
    }
  }

  if (!state.cryptoKey || !state.pwaAuthToken) {
    closeWs();
    $("pairingPrompt").classList.remove("hidden");
    $("composer").classList.add("hidden");
    setStatus("warn", "未绑定或需升级扫码");
    if (autoBindError) {
      $("pairingReason").textContent = `自动绑定未完成：${autoBindError}`;
    } else if (isStandalone()) {
      $("pairingReason").textContent =
        "独立应用（主屏幕模式）与浏览器存储相互隔离，或当前需要升级鉴权。请粘贴电脑端最新完整配对链接，或重新扫码绑定。";
    }
    return;
  }

  $("pairingPrompt").classList.add("hidden");
  $("composer").classList.remove("hidden");
  await updateQueueBadge();
  connectWs();
  await refreshRoomStatus();
  if (state.statusTimer) clearInterval(state.statusTimer);
  state.statusTimer = setInterval(refreshRoomStatus, 8000);
  if (state.uiTickTimer) clearInterval(state.uiTickTimer);
  state.uiTickTimer = setInterval(() => {
    if (state.incomingOffers.size > 0) renderIncomingOffers();
    if (state.outgoingOffers.size > 0) renderOutgoingOffers();
  }, 1000);

  const sp = new URLSearchParams(window.location.search);
  const sharedParts = [sp.get("shared_title"), sp.get("shared_text"), sp.get("shared_url")].filter(Boolean);
  if (sharedParts.length > 0) {
    $("textInput").value = sharedParts.join("\n");
    window.history.replaceState(null, "", `/r/${state.roomId}`);
    setFeedback("已载入分享内容，点击「发送文字」即可投递", "ok");
  }
  $("textInput").focus();
}

async function encryptOfflineItem(id, text, createdTs) {
  const encRes = await encryptJson(state.cryptoKey, { text, createdTs }, {
    roomId: state.roomId,
    msgType: "text",
    msgId: id,
    fileId: "-",
    chunkIndex: 0,
    ts: createdTs
  });
  return { id, createdTs, iv: encRes.ivBase64url, ciphertext: encRes.ciphertextBase64url };
}

async function decryptOfflineItem(item) {
  if (typeof item.text === "string") return item.text;
  const plain = await decryptBytes(
    state.cryptoKey,
    base64UrlToBytes(item.iv),
    base64UrlToBytes(item.ciphertext),
    {
      roomId: state.roomId,
      msgType: "text",
      msgId: item.id,
      fileId: "-",
      chunkIndex: 0,
      ts: item.createdTs
    }
  );
  const parsed = JSON.parse(decodeUtf8(plain));
  return parsed.text || "";
}

async function sendTextPayload(text, createdTs = Date.now(), fromQueueId = null) {
  const msgId = randomId(12);
  const ts = Date.now();
  const targetDeviceId = $("targetSelect")?.value || "";
  const aadParams = {
    roomId: state.roomId,
    msgType: "text",
    msgId,
    fileId: "-",
    chunkIndex: 0,
    ts
  };
  const encRes = await encryptJson(
    state.cryptoKey,
    { text, format: "plain", createdTs },
    aadParams
  );

  const res = await fetch("/api/send", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      v: 1,
      type: "text",
      roomId: state.roomId,
      msgId,
      deviceId: state.deviceId,
      ...(targetDeviceId ? { targetDeviceId } : {}),
      ts,
      iv: encRes.ivBase64url,
      ciphertext: encRes.ciphertextBase64url
    })
  });

  if (res.status === 409 || !res.ok) {
    const errBody = await res.json().catch(() => ({}));
    if (res.status === 409 && !fromQueueId) {
      const qid = randomId(12);
      const encryptedItem = await encryptOfflineItem(qid, text, createdTs);
      await enqueueOfflineText(encryptedItem);
      await updateQueueBadge();
      setStatus("warn", "已暂存待补发");
      setFeedback("目标设备离线，已加密暂存本地队列，对方上线后点「补发离线队列」", "error");
      return false;
    }
    throw new Error(friendlyError(errBody.code || `HTTP ${res.status}`));
  }

  const out = await res.json();
  if (!out.delivered || out.delivered < 1) {
    const firstCode = (out.acks && out.acks[0] && out.acks[0].code) || "ACK_TIMEOUT";
    throw new Error(friendlyError(firstCode));
  }
  if (fromQueueId) await removeOfflineItem(fromQueueId);
  await updateQueueBadge();
  const lockedCount = (out.acks || []).filter((a) => a.status === "locked").length;
  if (lockedCount > 0) {
    setStatus("locked", "电脑锁屏");
    setFeedback(`已暂存到 ${lockedCount} 台锁屏电脑，解锁后自动写入`, "ok");
  } else {
    setStatus("ok", `已送达 ${out.delivered} 台`);
    setFeedback(`已送达 ${out.delivered}/${out.totalTargets} 台设备`, "ok");
  }
  return true;
}

async function handleSendText(customText = null) {
  if (state.busy || !state.cryptoKey) return;
  const text = customText !== null ? customText : $("textInput").value;
  if (!text.trim()) return;
  state.busy = true;
  $("sendTextBtn").disabled = true;
  try {
    const ok = await sendTextPayload(text);
    if (ok && customText === null) $("textInput").value = "";
  } catch (err) {
    setFeedback(`发送失败：${err.message}`, "error");
  } finally {
    state.busy = false;
    $("sendTextBtn").disabled = false;
  }
}

async function handleRetryQueue() {
  if (state.busy || !state.cryptoKey) return;
  const items = await listOfflineQueue();
  if (!items.length) return;
  state.busy = true;
  try {
    let sent = 0;
    for (const item of items) {
      const plainText = await decryptOfflineItem(item);
      const ok = await sendTextPayload(plainText, item.createdTs, item.id);
      if (ok) sent++;
      else break;
    }
    if (sent > 0) setFeedback(`已补发 ${sent} 条离线消息`, "ok");
  } catch (err) {
    setFeedback(`补发失败：${err.message}`, "error");
  } finally {
    state.busy = false;
    await updateQueueBadge();
  }
}

async function handleFileSelect(file) {
  if (!file || state.busy || !state.cryptoKey) return;
  if (file.size > MAX_FILE_BYTES) {
    setFeedback(`文件超过 200 MB 上限（当前 ${(file.size / 1024 / 1024).toFixed(1)} MB）`, "error");
    $("fileInput").value = "";
    return;
  }
  if (!state.ws || state.ws.readyState !== WebSocket.OPEN) {
    setFeedback("当前未建立实时连接，无法等待对方确认接收，请稍候重连", "error");
    $("fileInput").value = "";
    return;
  }

  state.busy = true;
  setFeedback(`正在计算 ${file.name} 校验值…`);
  try {
    const fullBuf = await file.arrayBuffer();
    const fullSha = await sha256Hex(fullBuf);
    const chunkSize = chooseChunkSize(file.size);
    const totalChunks = Math.max(1, Math.ceil(file.size / chunkSize));
    const fileId = randomId(12);
    const createdTs = Date.now();
    const expiresAt = createdTs + OFFER_TTL_MS;
    const targetDeviceId = $("targetSelect")?.value || "";

    const meta = {
      fileId,
      name: file.name || "upload.bin",
      mime: file.type || "application/octet-stream",
      size: file.size,
      chunkSize,
      totalChunks,
      sha256: fullSha,
      senderDeviceId: state.deviceId,
      senderName: state.deviceName,
      createdTs,
      expiresAt
    };

    const offerState = {
      meta,
      file,
      targetDeviceId,
      cancelled: false,
      activeTransfers: 0,
      completedCount: 0,
      controllers: new Map()
    };
    state.outgoingOffers.set(fileId, offerState);

    const msgId = randomId(12);
    const enc = await encryptJson(state.cryptoKey, meta, {
      roomId: state.roomId,
      msgType: "file-offer",
      msgId,
      fileId,
      chunkIndex: 0,
      ts: createdTs
    });

    const res = await fetch("/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        v: 1,
        type: "file-offer",
        roomId: state.roomId,
        msgId,
        fileId,
        deviceId: state.deviceId,
        ...(targetDeviceId ? { targetDeviceId } : {}),
        ts: createdTs,
        iv: enc.ivBase64url,
        ciphertext: enc.ciphertextBase64url
      })
    });
    if (!res.ok) {
      state.outgoingOffers.delete(fileId);
      const e = await res.json().catch(() => ({}));
      throw new Error(friendlyError(e.code || `HTTP ${res.status}`));
    }
    const out = await res.json();
    if (!out.delivered || out.delivered < 1) {
      state.outgoingOffers.delete(fileId);
      const code = (out.acks && out.acks[0] && out.acks[0].code) || "ACK_TIMEOUT";
      throw new Error(friendlyError(code));
    }

    renderOutgoingOffers();
    setFeedback(`已向 ${out.delivered} 台设备发出通知，等待对方点击「接收」（5 分钟有效）`, "ok");
  } catch (err) {
    setFeedback(`发起文件分享失败：${err.message}`, "error");
  } finally {
    state.busy = false;
    $("fileInput").value = "";
  }
}

$("sendTextBtn").addEventListener("click", () => handleSendText());
$("pasteSendBtn").addEventListener("click", async () => {
  try {
    const clip = await navigator.clipboard.readText();
    if (!clip || !clip.trim()) {
      setFeedback("手机剪贴板为空", "error");
      return;
    }
    await handleSendText(clip);
  } catch {
    setFeedback("浏览器未授权读取剪贴板，请长按输入框手动粘贴", "error");
  }
});
$("testSendBtn").addEventListener("click", () => handleSendText("跨端快投配对测试成功 ✅"));
$("retryQueueBtn").addEventListener("click", () => handleRetryQueue());
$("clearTextsBtn").addEventListener("click", () => {
  state.receivedTexts = [];
  renderReceivedTexts();
});
$("fileInput").addEventListener("change", (e) => {
  if (e.target.files?.[0]) handleFileSelect(e.target.files[0]);
});
$("bindBtn").addEventListener("click", async () => {
  try {
    await tryBindFromPairingUrl($("pairingUrlInput").value);
    window.history.replaceState(null, "", `/r/${state.roomId}`);
    await initPairing();
    setFeedback("绑定成功", "ok");
  } catch (err) {
    $("pairingReason").textContent = err.message;
  }
});
$("resetPairBtn").addEventListener("click", async () => {
  closeWs();
  await clearPairing();
  state.roomId = null;
  state.cryptoKey = null;
  state.pwaAuthToken = null;
  state.incomingOffers.clear();
  state.outgoingOffers.clear();
  state.acceptedFiles.clear();
  state.incomingTransfers.clear();
  state.receivedTexts = [];
  renderIncomingOffers();
  renderOutgoingOffers();
  renderReceivedTexts();
  window.history.replaceState(null, "", "/");
  await initPairing();
});

if ("serviceWorker" in navigator) {
  navigator.serviceWorker.register("/sw.js").catch(() => {});
}

window.addEventListener("hashchange", () => {
  if (parsePairingUrl(window.location.href)) {
    initPairing();
  }
});

if ("launchQueue" in window && typeof window.launchQueue?.setConsumer === "function") {
  window.launchQueue.setConsumer((launchParams) => {
    if (launchParams?.targetURL && parsePairingUrl(launchParams.targetURL)) {
      tryBindFromPairingUrl(launchParams.targetURL)
        .then(() => {
          window.history.replaceState(null, "", `/r/${state.roomId}`);
          return initPairing();
        })
        .catch(() => {});
    }
  });
}

initPairing();
