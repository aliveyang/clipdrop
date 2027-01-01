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
import {
  clearPartialReceiveFiles,
  createReceiveSink,
  loadPartialReceiveMeta,
  supportsOpfsStreaming
} from "./file-sink.js";
import { consumePendingShare, formatSharedText } from "./share-target.js";
import { filterPeersExcludingSelf, formatPeerLabel } from "./peer-utils.js";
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
  TransferStore,
  buildAcceptPayload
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
const LAST_PAIRED_KEY = "clipdrop_last_paired";

function setLastPairedFlag(paired) {
  try {
    if (paired) localStorage.setItem(LAST_PAIRED_KEY, "1");
    else localStorage.removeItem(LAST_PAIRED_KEY);
  } catch {
    // Ignore storage errors
  }
}

function hasLastPairedFlag() {
  try {
    return localStorage.getItem(LAST_PAIRED_KEY) === "1";
  } catch {
    return false;
  }
}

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
  receivedTexts: [],
  peerNames: [],
  peersSig: null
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

function updateFooter() {
  const el = $("deviceInfo");
  if (!el) return;
  if (store.hasActiveTransfers()) {
    el.textContent = "文件传输中，请保持页面亮屏";
    return;
  }
  if (state.peerNames.length > 0) {
    el.textContent = `已连接：${state.peerNames.join("、")}`;
  } else {
    el.textContent = "";
  }
}

function rerenderIncoming() {
  renderIncomingOffers(store, {
    onAccept: acceptIncomingOffer,
    onDismiss: dismissIncomingOffer
  });
  updateFooter();
}

function rerenderOutgoing() {
  renderOutgoingOffers(store, {
    onCancel: cancelOutgoingOffer
  });
  updateFooter();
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
  $("retryQueueBar").classList.toggle("hidden", items.length === 0);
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
  onRevoked: () => setStatus("warn", "配对已失效，请重新扫码")
});

let inFlightStatusPromise = null;

function refreshRoomStatus() {
  if (!state.roomId) return Promise.resolve();
  if (inFlightStatusPromise) return inFlightStatusPromise;
  inFlightStatusPromise = (async () => {
    try {
      const res = await fetch(`/api/room/status?roomId=${encodeURIComponent(state.roomId)}`, {
        headers: state.pwaAuthToken ? { "X-PWA-Auth-Token": state.pwaAuthToken } : {}
      });
      if (!res.ok) return;
      const data = await res.json();
      const peers = filterPeersExcludingSelf(data.devices || [], state.deviceId);
      state.peerNames = peers.map((d) => d.name);

      const peersSig = peers.map((p) => `${p.deviceId}:${p.name}:${p.status}`).join("|");
      if (peersSig !== state.peersSig) {
        state.peersSig = peersSig;
        const sel = $("targetSelect");
        const prev = sel.value;
        sel.innerHTML = `<option value="">全部设备</option>`;
        for (const p of peers) {
          const opt = document.createElement("option");
          opt.value = p.deviceId;
          opt.textContent = formatPeerLabel(p);
          sel.appendChild(opt);
        }
        sel.value = peers.some((p) => p.deviceId === prev) ? prev : "";
      }

      const wsConnected = wsSession.isOpen();
      if (peers.length === 0) {
        setStatus("warn", wsConnected ? "仅本机在线" : "等待设备在线");
        updateFooter();
        return;
      }
      const anyLocked = peers.some((d) => d.status === "locked");
      if (anyLocked) {
        setStatus("locked", "目标已锁屏");
      } else {
        setStatus(wsConnected ? "ok" : "relay", `在线 · ${peers.length} 台`);
      }
      updateFooter();
    } catch {
      setStatus("warn", "网络不可达");
    } finally {
      inFlightStatusPromise = null;
    }
  })();
  return inFlightStatusPromise;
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
      streamOfferToPeer(res.offer, receiverId, res.controller, acc.receivedChunks);
    }
    return;
  }

  if (env.type === "file-cancel") {
    const cancelMsg = JSON.parse(decodeUtf8(plainBytes));
    const isTransient = cancelMsg.reason === "transfer_failed";
    if (store.cancelIncoming(cancelMsg.fileId, isTransient ? "发送端传输中断，可重试续传" : "发送端已取消", isTransient)) {
      if (!isTransient) clearPartialReceiveFiles(cancelMsg.fileId).catch(() => {});
      rerenderIncoming();
      releaseWakeLockIfIdle();
    }
    wsSession.sendAck(env.msgId, "ok");
    return;
  }

  if (env.type === "file-meta") {
    const meta = JSON.parse(decodeUtf8(plainBytes));
    const check = store.validateIncomingMeta(meta);
    if (!check.ok) {
      wsSession.sendAck(env.msgId, "error", check.code);
      return;
    }
    const resumeChunks = await loadPartialReceiveMeta(meta.fileId, meta);
    const sink = await createReceiveSink(meta.fileId, meta, { resumeChunks });
    const res = store.registerIncomingMeta(meta, sink, Date.now(), resumeChunks);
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
      store.cancelIncoming(env.fileId, err.message || "写入缓存失败");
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

    tr.sink = null;
    store.completeIncoming(env.fileId);
    setFeedback(`已保存：${tr.meta.name}`, "ok");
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
      `该文件约 ${formatBytes(current.size)}（超过 50 MB），当前浏览器需在内存中接收，是否继续？`
    );
    if (!ok) return;
  }

  const resumeChunks = await loadPartialReceiveMeta(fileId, current);
  const res = store.beginAccept(fileId);
  if (!res.ok) {
    if (res.reason === "PAYLOAD_TOO_LARGE") setFeedback("文件超过 200 MB 上限", "error");
    rerenderIncoming();
    return;
  }
  const offer = res.offer;
  offer.receivedChunks = resumeChunks.length;
  rerenderIncoming();
  await acquireWakeLock();

  try {
    await sendEncryptedEnvelope(getAuth(), {
      type: "file-accept",
      fileId,
      targetDeviceId: offer.senderDeviceId,
      plaintext: buildAcceptPayload(fileId, state.deviceId, state.deviceName, resumeChunks)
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
  clearPartialReceiveFiles(fileId).catch(() => {});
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

async function streamOfferToPeer(st, receiverDeviceId, controller, skipChunks = []) {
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

    const skipSet = new Set(
      (Array.isArray(skipChunks) ? skipChunks : []).filter(
        (i) => Number.isInteger(i) && i >= 0 && i < meta.totalChunks
      )
    );
    let completed = skipSet.size;
    if (completed > 0) {
      store.updateOutgoingProgress(meta.fileId, receiverDeviceId, completed);
      rerenderOutgoing();
    }
    const queue = Array.from({ length: meta.totalChunks }, (_, i) => i).filter((i) => !skipSet.has(i));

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
    setFeedback(`已发送完成：${meta.name}`, "ok");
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
    throw new Error("配对链接无效，请重新扫描电脑端二维码");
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
  setLastPairedFlag(true);
  state.roomId = parsed.roomId;
  state.cryptoKey = cryptoKey;
  state.pwaAuthToken = parsed.pwaAuthToken;
  state.deviceId = deviceId;
  state.deviceName = deviceName;
}

function closeMoreMenu() {
  $("moreMenu").classList.add("hidden");
  $("moreMenuBtn").setAttribute("aria-expanded", "false");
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
    autoBindError = "配对链接不完整，请复制电脑端的完整链接手动绑定";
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
    setLastPairedFlag(false);
    wsSession.close();
    if (state.statusTimer) {
      clearInterval(state.statusTimer);
      state.statusTimer = null;
    }
    if (state.uiTickTimer) {
      clearInterval(state.uiTickTimer);
      state.uiTickTimer = null;
    }
    state.peersSig = null;
    closeMoreMenu();
    $("menuWrap").classList.add("hidden");
    $("pairingPrompt").classList.remove("hidden");
    $("composer").classList.add("hidden");
    state.peerNames = [];
    updateFooter();
    setStatus("warn", "未绑定");
    if (autoBindError) {
      $("pairingReason").textContent = autoBindError;
    } else if (isStandalone()) {
      $("pairingReason").textContent = "主屏幕应用需单独绑定一次，请粘贴电脑端配对链接。";
    } else {
      $("pairingReason").textContent = "扫描电脑端二维码，或粘贴完整配对链接。";
    }
    return;
  }

  setLastPairedFlag(true);
  $("pairingPrompt").classList.add("hidden");
  $("composer").classList.remove("hidden");
  $("menuWrap").classList.remove("hidden");
  wsSession.connect(getAuth());
  updateQueueBadge();
  refreshRoomStatus();
  if (state.statusTimer) clearInterval(state.statusTimer);
  state.statusTimer = setInterval(refreshRoomStatus, 8000);
  if (state.uiTickTimer) clearInterval(state.uiTickTimer);
  state.uiTickTimer = setInterval(() => {
    if (store.expireStalledIncoming()) {
      setFeedback("文件接收超时，已中止并清理缓存", "error");
      rerenderIncoming();
      releaseWakeLockIfIdle();
    }
    tickCountdowns(store, rerenderIncoming, rerenderOutgoing);
  }, 1000);

  const sp = new URLSearchParams(window.location.search);
  const hasSharedFlag = sp.get("shared") === "1";
  const actionParam = sp.get("action") || "";
  const pendingShare = hasSharedFlag ? await consumePendingShare() : null;
  const fallbackText = formatSharedText({
    title: sp.get("shared_title") || "",
    text: sp.get("shared_text") || "",
    url: sp.get("shared_url") || ""
  });

  if (pendingShare) {
    if (pendingShare.text) {
      $("textInput").value = pendingShare.text;
    }
    if (pendingShare.files.length > 0) {
      const file = pendingShare.files[0];
      setFeedback(`已载入分享文件：${file.name || "文件"}`, "ok");
      waitForWsOpen(3000).then(() => handleFileSelect(file));
    } else if (pendingShare.text) {
      setFeedback("已载入分享内容，点「发送」即可投递", "ok");
    }
    window.history.replaceState(null, "", `/r/${state.roomId}`);
  } else if (fallbackText) {
    $("textInput").value = fallbackText;
    window.history.replaceState(null, "", `/r/${state.roomId}`);
    setFeedback("已载入分享内容，点「发送」即可投递", "ok");
  } else if (hasSharedFlag) {
    window.history.replaceState(null, "", `/r/${state.roomId}`);
  }

  if (actionParam === "file") {
    window.history.replaceState(null, "", `/r/${state.roomId}`);
    setFeedback("点「文件」选择要发送的内容", "ok");
  } else if (actionParam === "text") {
    window.history.replaceState(null, "", `/r/${state.roomId}`);
  }
  $("textInput").focus();
}

function waitForWsOpen(timeoutMs = 3000) {
  if (wsSession.isOpen()) return Promise.resolve();
  return new Promise((resolve) => {
    const start = Date.now();
    const timer = setInterval(() => {
      if (wsSession.isOpen() || Date.now() - start >= timeoutMs) {
        clearInterval(timer);
        resolve();
      }
    }, 100);
  });
}

let lastVisibilityRefreshTs = 0;

document.addEventListener("visibilitychange", () => {
  if (document.visibilityState === "visible" && state.cryptoKey && state.pwaAuthToken) {
    if (!wsSession.isActive()) {
      wsSession.connect(getAuth());
    }
    const now = Date.now();
    if (now - lastVisibilityRefreshTs >= 1500) {
      lastVisibilityRefreshTs = now;
      refreshRoomStatus();
    }
  }
});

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
      setFeedback("设备离线，已暂存本地队列", "error");
      return false;
    }
    throw new Error(friendlyError("DEVICE_OFFLINE"));
  }

  const out = resp.result;
  if (fromQueueId) await removeOfflineItem(fromQueueId);
  await updateQueueBadge();
  const lockedCount = (out.acks || []).filter((a) => a.status === "locked").length;
  if (lockedCount > 0) {
    setStatus("locked", "目标已锁屏");
    setFeedback(`已暂存至 ${lockedCount} 台锁屏电脑，解锁后自动写入`, "ok");
  } else {
    setStatus("ok", `在线 · ${out.delivered} 台`);
    setFeedback(`已送达 ${out.delivered} 台设备`, "ok");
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
  $("retryQueueBtn").disabled = true;
  try {
    let sent = 0;
    for (const item of items) {
      const plainText = await decryptOfflineItem(item);
      const ok = await sendTextPayload(plainText, item.createdTs, item.id);
      if (ok) sent++;
      else break;
    }
    if (sent > 0) setFeedback(`已补发 ${sent} 条消息`, "ok");
  } catch (err) {
    setFeedback(`补发失败：${err.message}`, "error");
  } finally {
    state.busy = false;
    $("retryQueueBtn").disabled = false;
    await updateQueueBadge();
  }
}

async function handleFileSelect(file) {
  if (!file || state.busy || !state.cryptoKey) return;
  if (file.size > MAX_FILE_BYTES) {
    setFeedback(`文件超过 200 MB 上限（${(file.size / 1024 / 1024).toFixed(1)} MB）`, "error");
    $("fileInput").value = "";
    return;
  }
  if (!wsSession.isOpen()) {
    setFeedback("当前未连接，请稍候重试", "error");
    $("fileInput").value = "";
    return;
  }

  state.busy = true;
  setFeedback(`正在准备 ${file.name}…`);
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
    setFeedback(`已通知 ${out.delivered} 台设备，等待对方接收`, "ok");
  } catch (err) {
    setFeedback(`分享失败：${err.message}`, "error");
  } finally {
    state.busy = false;
    $("fileInput").value = "";
  }
}

$("sendTextBtn").addEventListener("click", () => handleSendText());
$("textInput").addEventListener("keydown", (e) => {
  if ((e.ctrlKey || e.metaKey) && e.key === "Enter") {
    e.preventDefault();
    handleSendText();
  }
});
$("textInput").addEventListener("paste", (e) => {
  const file = e.clipboardData?.files?.[0];
  if (file) {
    e.preventDefault();
    handleFileSelect(file);
  }
});

$("pasteSendBtn").addEventListener("click", async () => {
  try {
    const clip = await navigator.clipboard.readText();
    if (!clip || !clip.trim()) {
      setFeedback("剪贴板为空", "error");
      return;
    }
    await handleSendText(clip);
  } catch {
    setFeedback("未授权读取剪贴板，请长按输入框粘贴", "error");
  }
});

$("retryQueueBtn").addEventListener("click", () => handleRetryQueue());
$("clearTextsBtn").addEventListener("click", () => {
  state.receivedTexts = [];
  renderReceivedTexts(state.receivedTexts);
});
$("pickFileBtn").addEventListener("click", () => $("fileInput").click());
$("fileInput").addEventListener("change", (e) => {
  if (e.target.files?.[0]) handleFileSelect(e.target.files[0]);
});

const composerBox = $("composerBox");
let dragDepth = 0;
composerBox.addEventListener("dragenter", (e) => {
  if (e.dataTransfer?.types?.includes("Files")) {
    e.preventDefault();
    dragDepth += 1;
    composerBox.classList.add("dragover");
  }
});
composerBox.addEventListener("dragover", (e) => {
  if (e.dataTransfer?.types?.includes("Files")) {
    e.preventDefault();
  }
});
composerBox.addEventListener("dragleave", () => {
  dragDepth = Math.max(0, dragDepth - 1);
  if (dragDepth === 0) composerBox.classList.remove("dragover");
});
composerBox.addEventListener("drop", (e) => {
  e.preventDefault();
  dragDepth = 0;
  composerBox.classList.remove("dragover");
  if (e.dataTransfer?.files?.[0]) handleFileSelect(e.dataTransfer.files[0]);
});

$("bindBtn").addEventListener("click", async () => {
  try {
    await tryBindFromPairingUrl($("pairingUrlInput").value);
    window.history.replaceState(null, "", `/r/${state.roomId}`);
    await initPairing();
    setFeedback("已绑定", "ok");
  } catch (err) {
    $("pairingReason").textContent = err.message;
  }
});

$("moreMenuBtn").addEventListener("click", (e) => {
  e.stopPropagation();
  const open = $("moreMenu").classList.toggle("hidden") === false;
  $("moreMenuBtn").setAttribute("aria-expanded", String(open));
});
document.addEventListener("click", (e) => {
  if (!$("menuWrap").contains(e.target)) closeMoreMenu();
});
document.addEventListener("keydown", (e) => {
  if (e.key === "Escape") closeMoreMenu();
});

$("resetPairBtn").addEventListener("click", async () => {
  closeMoreMenu();
  if (!window.confirm("重新绑定会清除当前设备配对，确定继续？")) return;
  wsSession.close();
  await clearPairing();
  setLastPairedFlag(false);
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

if (hasLastPairedFlag()) {
  $("composer").classList.remove("hidden");
  $("menuWrap").classList.remove("hidden");
}

initPairing();
