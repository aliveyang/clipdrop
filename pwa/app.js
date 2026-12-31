import {
  base64UrlToBytes,
  chooseChunkSize,
  decodeBinaryWsFrame,
  decodeUtf8,
  decryptBytes,
  encryptJson,
  importRoomKey,
  parsePairingUrl,
  randomId
} from "./crypto.js";
import { createReceiveSink, supportsOpfsStreaming } from "./file-sink.js";
import { sha256BlobStream } from "./sha256.js";
import {
  clearPairing,
  enqueueOfflineText,
  listOfflineQueue,
  loadPairing,
  removeOfflineItem,
  savePairing
} from "./storage.js";
import {
  MAX_FILE_BYTES,
  OFFER_TTL_MS,
  ReplayGuard,
  TransferStore
} from "./transfer-fsm.js";
import {
  WsSession,
  friendlyError,
  sendEncryptedBinaryChunk,
  sendEncryptedEnvelope
} from "./transport.js";
import {
  $,
  formatBytes,
  renderIncomingOffers,
  renderOutgoingOffers,
  renderReceivedTexts,
  setFeedback,
  setStatus,
  tickCountdowns
} from "./ui.js";

const WARN_MEMORY_BYTES = 50 * 1024 * 1024;
const CHUNK_CONCURRENCY = 4;

const store = new TransferStore();
const replayGuard = new ReplayGuard();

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
  receivedTexts: []
};

function getAuth() {
  return {
    roomId: state.roomId,
    cryptoKey: state.cryptoKey,
    pwaAuthToken: state.pwaAuthToken,
    deviceId: state.deviceId,
    deviceName: state.deviceName
  };
}

function isStandalone() {
  return (
    window.matchMedia?.("(display-mode: standalone)").matches ||
    window.navigator.standalone === true
  );
}

function detectDeviceName() {
  const ua = navigator.userAgent || "";
  if (/iPhone/i.test(ua)) return "iPhone";
  if (/iPad/i.test(ua)) return "iPad";
  if (/Android/i.test(ua)) return "Android 手机";
  return "网页端";
}

function rerenderIncoming() {
  renderIncomingOffers(store, {
    onAccept: acceptIncomingOffer,
    onDismiss: dismissIncomingOffer
  });
}

function rerenderOutgoing() {
  renderOutgoingOffers(store, {
    onCancel: cancelOutgoingOffer
  });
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
  if (store.hasActiveTransfers()) return;
  try {
    if (state.wakeLock) {
      await state.wakeLock.release();
      state.wakeLock = null;
    }
  } catch {
    // Ignore
  }
}

async function updateQueueBadge() {
  const items = await listOfflineQueue();
  $("queueCount").textContent = String(items.length);
  $("retryQueueBtn").classList.toggle("hidden", items.length === 0);
}

const wsSession = new WsSession({
  onOpen: () => refreshRoomStatus(),
  onTextFrame: (rawText) => handleWsTextFrame(rawText),
  onBinaryFrame: (buf) => handleWsBinaryFrame(buf),
  onDisconnect: () => {
    const incomingChanged = store.abortAllOnDisconnect();
    rerenderOutgoing();
    if (incomingChanged) {
      rerenderIncoming();
      releaseWakeLockIfIdle();
    }
  },
  onRevoked: () => setStatus("warn", "房间已失效，请重新扫码")
});

async function refreshRoomStatus() {
  if (!state.roomId) return;
  try {
    const res = await fetch(`/api/room/status?roomId=${encodeURIComponent(state.roomId)}`);
    if (!res.ok) return;
    const data = await res.json();
    const peers = (data.devices || []).filter((d) => d.deviceId !== state.deviceId);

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

    const wsConnected = wsSession.isOpen();
    if (peers.length === 0) {
      setStatus("warn", wsConnected ? "仅本机在线" : "未检测到其他设备");
      $("deviceInfo").textContent = "等待其他电脑或设备上线…";
      return;
    }
    const anyLocked = peers.some((d) => d.status === "locked");
    if (anyLocked) {
      setStatus("locked", "目标电脑锁屏");
    } else {
      setStatus(wsConnected ? "ok" : "relay", `双向加密在线 · ${peers.length} 台对端`);
    }
    $("deviceInfo").textContent = `同房间设备：${peers.map((d) => d.name).join("、")}`;
  } catch {
    setStatus("warn", "网络不可达");
  }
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
    if (env.deviceId && store.handlePeerOffline(env.deviceId)) {
      rerenderIncoming();
      releaseWakeLockIfIdle();
    }
    return;
  }
  if (env.roomId !== state.roomId) {
    wsSession.sendAck(env.msgId, "error", "INVALID_ENVELOPE");
    return;
  }
  if (!replayGuard.check(env.msgId, env.ts)) {
    wsSession.sendAck(env.msgId, "error", "REPLAY_OR_EXPIRED");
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
    wsSession.sendAck(env.msgId, "error", "DECRYPT_FAILED");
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
    renderReceivedTexts(state.receivedTexts);
    wsSession.sendAck(env.msgId, "ok");
    return;
  }

  if (env.type === "file-offer") {
    const offer = JSON.parse(decodeUtf8(plainBytes));
    store.receiveOffer(offer, env.deviceId);
    rerenderIncoming();
    wsSession.sendAck(env.msgId, "ok");
    return;
  }

  if (env.type === "file-accept") {
    const acc = JSON.parse(decodeUtf8(plainBytes));
    const receiverId = acc.receiverDeviceId || env.deviceId || "";
    const res = store.beginOutgoingStream(acc.fileId, receiverId);
    if (!res.ok) {
      wsSession.sendAck(env.msgId, "error", res.code);
      return;
    }
    wsSession.sendAck(env.msgId, "ok");
    if (!res.duplicate) {
      streamOfferToPeer(res.offer, receiverId, res.controller);
    }
    return;
  }

  if (env.type === "file-cancel") {
    const cancelMsg = JSON.parse(decodeUtf8(plainBytes));
    if (store.cancelIncoming(cancelMsg.fileId, "发送端已取消分享")) {
      rerenderIncoming();
      releaseWakeLockIfIdle();
    }
    wsSession.sendAck(env.msgId, "ok");
    return;
  }

  if (env.type === "file-meta") {
    const meta = JSON.parse(decodeUtf8(plainBytes));
    // Pure validation before allocating OPFS/memory sink
    const check = store.validateIncomingMeta(meta);
    if (!check.ok) {
      wsSession.sendAck(env.msgId, "error", check.code);
      return;
    }
    const sink = await createReceiveSink(meta.fileId, meta);
    const res = store.registerIncomingMeta(meta, sink);
    if (!res.ok) {
      sink.abort();
      wsSession.sendAck(env.msgId, "error", res.code);
      return;
    }
    wsSession.sendAck(env.msgId, "ok");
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
    wsSession.sendAck(meta.msgId, "error", "INVALID_ENVELOPE");
    return;
  }
  if (!replayGuard.check(meta.msgId, meta.ts)) {
    wsSession.sendAck(meta.msgId, "error", "REPLAY_OR_EXPIRED");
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
    wsSession.sendAck(meta.msgId, "error", "DECRYPT_FAILED");
    return;
  }
  await processDecryptedChunk(meta, plainBytes);
}

async function processDecryptedChunk(env, plainBytes) {
  const begin = store.beginIncomingChunk(env.fileId, env.chunkIndex, plainBytes);
  if (!begin.ok) {
    wsSession.sendAck(env.msgId, "error", begin.code);
    return;
  }
  if (begin.duplicate) {
    wsSession.sendAck(env.msgId, "ok");
    return;
  }
  const { transfer: tr } = begin;
  if (tr.sink) {
    try {
      await tr.sink.write(env.chunkIndex, plainBytes);
    } catch (err) {
      store.cancelIncoming(env.fileId, err.message || "写入本地缓存失败");
      rerenderIncoming();
      await releaseWakeLockIfIdle();
      wsSession.sendAck(env.msgId, "error", "INVALID_ENVELOPE");
      return;
    }
  }
  const commit = store.commitIncomingChunk(env.fileId, env.chunkIndex);
  if (!commit.ok) {
    wsSession.sendAck(env.msgId, "error", "OFFER_CANCELLED");
    return;
  }
  if (!commit.shouldFinalize) {
    rerenderIncoming();
    wsSession.sendAck(env.msgId, "ok");
    return;
  }

  try {
    const { blob, cleanup } = await tr.sink.finalize();
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = tr.meta.name || "download.bin";
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => {
      URL.revokeObjectURL(url);
      cleanup();
    }, 15_000);

    // Detach sink before completeIncoming so its abort() does not delete the file mid-download
    tr.sink = null;
    store.completeIncoming(env.fileId);
    setFeedback(`已接收并开始保存：${tr.meta.name}`, "ok");
    wsSession.sendAck(env.msgId, "ok");
  } catch (err) {
    store.cancelIncoming(env.fileId, err.message || "文件校验失败");
    wsSession.sendAck(env.msgId, "error", "INVALID_ENVELOPE");
  } finally {
    rerenderIncoming();
    await releaseWakeLockIfIdle();
  }
}

async function acceptIncomingOffer(fileId) {
  const current = store.incoming.get(fileId);
  if (!current) return;
  if (current.size > WARN_MEMORY_BYTES && !(await supportsOpfsStreaming())) {
    const ok = window.confirm(
      `该文件大小约 ${formatBytes(current.size)}，超过 50 MB。当前浏览器不支持流式缓存，需在内存中拼装文件，是否继续接收？`
    );
    if (!ok) return;
  }

  const res = store.beginAccept(fileId);
  if (!res.ok) {
    if (res.reason === "PAYLOAD_TOO_LARGE") setFeedback("文件超过 200 MB 上限，无法接收", "error");
    rerenderIncoming();
    return;
  }
  const offer = res.offer;
  rerenderIncoming();
  await acquireWakeLock();

  try {
    await sendEncryptedEnvelope(getAuth(), {
      type: "file-accept",
      fileId,
      targetDeviceId: offer.senderDeviceId,
      plaintext: {
        fileId,
        receiverDeviceId: state.deviceId,
        receiverName: state.deviceName
      }
    });
    store.confirmAccept(fileId);
  } catch (err) {
    store.rollbackAccept(fileId, err.message);
    setFeedback(`请求接收失败：${err.message}`, "error");
    rerenderIncoming();
    await releaseWakeLockIfIdle();
  }
}

function dismissIncomingOffer(fileId) {
  store.dismissIncoming(fileId);
  rerenderIncoming();
  releaseWakeLockIfIdle();
}

async function cancelOutgoingOffer(fileId) {
  const st = store.cancelOutgoing(fileId);
  if (!st) return;
  rerenderOutgoing();
  try {
    await sendEncryptedEnvelope(getAuth(), {
      type: "file-cancel",
      fileId,
      targetDeviceId: st.targetDeviceId,
      plaintext: { fileId, reason: "cancelled" }
    });
  } catch {
    // Best-effort cancel notification
  }
  await releaseWakeLockIfIdle();
}

async function streamOfferToPeer(st, receiverDeviceId, controller) {
  rerenderOutgoing();
  await acquireWakeLock();
  let succeeded = false;

  try {
    const { meta, file } = st;
    const auth = getAuth();

    await sendEncryptedEnvelope(auth, {
      type: "file-meta",
      fileId: meta.fileId,
      targetDeviceId: receiverDeviceId,
      signal: controller.signal,
      plaintext: {
        fileId: meta.fileId,
        name: meta.name,
        mime: meta.mime,
        size: meta.size,
        chunkSize: meta.chunkSize,
        totalChunks: meta.totalChunks,
        sha256: meta.sha256,
        createdTs: meta.createdTs
      }
    });

    let completed = 0;
    const queue = Array.from({ length: meta.totalChunks }, (_, i) => i);

    async function worker() {
      try {
        while (!controller.signal.aborted && queue.length > 0) {
          const idx = queue.shift();
          const start = idx * meta.chunkSize;
          const end = Math.min(file.size, start + meta.chunkSize);
          const plainBytes = new Uint8Array(await file.slice(start, end).arrayBuffer());
          await sendEncryptedBinaryChunk(auth, {
            fileId: meta.fileId,
            chunkIndex: idx,
            totalChunks: meta.totalChunks,
            targetDeviceId: receiverDeviceId,
            plainBytes,
            signal: controller.signal
          });
          completed += 1;
          store.updateOutgoingProgress(meta.fileId, receiverDeviceId, completed);
          rerenderOutgoing();
        }
      } catch (err) {
        controller.abort();
        throw err;
      }
    }

    const workers = Array.from({ length: CHUNK_CONCURRENCY }, () => worker());
    const settled = await Promise.allSettled(workers);
    const failed =
      settled.find((r) => r.status === "rejected" && r.reason?.name !== "AbortError") ||
      settled.find((r) => r.status === "rejected");
    if (failed) throw failed.reason;
    if (controller.signal.aborted) throw new DOMException("Aborted", "AbortError");

    succeeded = true;
    setFeedback(`已完成向对方传输：${meta.name}`, "ok");
  } catch (err) {
    if (err?.name !== "AbortError") {
      setFeedback(`文件传输失败：${err.message}`, "error");
    }
  } finally {
    store.finishOutgoingStream(st.meta.fileId, receiverDeviceId, succeeded);
    rerenderOutgoing();
    await releaseWakeLockIfIdle();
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
    wsSession.close();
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
  wsSession.connect(getAuth());
  await refreshRoomStatus();
  if (state.statusTimer) clearInterval(state.statusTimer);
  state.statusTimer = setInterval(refreshRoomStatus, 8000);
  if (state.uiTickTimer) clearInterval(state.uiTickTimer);
  state.uiTickTimer = setInterval(
    () => tickCountdowns(store, rerenderIncoming, rerenderOutgoing),
    1000
  );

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
  const encRes = await encryptJson(
    state.cryptoKey,
    { text, createdTs },
    { roomId: state.roomId, msgType: "text", msgId: id, fileId: "-", chunkIndex: 0, ts: createdTs }
  );
  return { id, createdTs, iv: encRes.ivBase64url, ciphertext: encRes.ciphertextBase64url };
}

async function decryptOfflineItem(item) {
  if (typeof item.text === "string") return item.text;
  const plain = await decryptBytes(
    state.cryptoKey,
    base64UrlToBytes(item.iv),
    base64UrlToBytes(item.ciphertext),
    { roomId: state.roomId, msgType: "text", msgId: item.id, fileId: "-", chunkIndex: 0, ts: item.createdTs }
  );
  return JSON.parse(decodeUtf8(plain)).text || "";
}

async function sendTextPayload(text, createdTs = Date.now(), fromQueueId = null) {
  const targetDeviceId = $("targetSelect")?.value || "";
  const resp = await sendEncryptedEnvelope(getAuth(), {
    type: "text",
    targetDeviceId,
    plaintext: { text, format: "plain", createdTs },
    allowOfflineStatus: true
  });

  if (resp.offline) {
    if (!fromQueueId) {
      const qid = randomId(12);
      await enqueueOfflineText(await encryptOfflineItem(qid, text, createdTs));
      await updateQueueBadge();
      setStatus("warn", "已暂存待补发");
      setFeedback("目标设备离线，已加密暂存本地队列，对方上线后点「补发离线队列」", "error");
      return false;
    }
    throw new Error(friendlyError("DEVICE_OFFLINE"));
  }

  const out = resp.result;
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
  if (!wsSession.isOpen()) {
    setFeedback("当前未建立实时连接，无法等待对方确认接收，请稍候重连", "error");
    $("fileInput").value = "";
    return;
  }

  state.busy = true;
  setFeedback(`正在流式计算 ${file.name} 校验值…`);
  try {
    const fullSha = await sha256BlobStream(file);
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

    store.addOutgoing(meta, file, targetDeviceId);
    let out;
    try {
      const resp = await sendEncryptedEnvelope(getAuth(), {
        type: "file-offer",
        fileId,
        targetDeviceId,
        plaintext: meta
      });
      out = resp.result;
    } catch (err) {
      store.outgoing.delete(fileId);
      throw err;
    }

    rerenderOutgoing();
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
  renderReceivedTexts(state.receivedTexts);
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
  wsSession.close();
  await clearPairing();
  state.roomId = null;
  state.cryptoKey = null;
  state.pwaAuthToken = null;
  store.clear();
  replayGuard.clear();
  state.receivedTexts = [];
  rerenderIncoming();
  rerenderOutgoing();
  renderReceivedTexts(state.receivedTexts);
  window.history.replaceState(null, "", "/");
  await initPairing();
});

if ("serviceWorker" in navigator) {
  navigator.serviceWorker.register("/sw.js").catch(() => {});
}

window.addEventListener("hashchange", () => {
  if (parsePairingUrl(window.location.href)) initPairing();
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
