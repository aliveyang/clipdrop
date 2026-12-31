import {
  chooseChunkSize,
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

const state = {
  roomId: null,
  cryptoKey: null,
  wakeLock: null,
  busy: false
};

function isStandalone() {
  return (
    window.matchMedia?.("(display-mode: standalone)").matches ||
    window.navigator.standalone === true
  );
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
    if ("wakeLock" in navigator) {
      state.wakeLock = await navigator.wakeLock.request("screen");
    }
  } catch {
    // Non-fatal if battery saver blocks WakeLock
  }
}

async function releaseWakeLock() {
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

async function refreshRoomStatus() {
  if (!state.roomId) return;
  try {
    const res = await fetch(`/api/room/status?roomId=${encodeURIComponent(state.roomId)}`);
    if (!res.ok) return;
    const data = await res.json();
    if (data.onlineCount === 0) {
      setStatus("warn", "电脑离线");
      $("deviceInfo").textContent = "未检测到在线电脑，请检查托盘客户端";
      return;
    }
    const anyLocked = (data.devices || []).some((d) => d.status === "locked");
    if (anyLocked) {
      setStatus("locked", "电脑锁屏");
    } else {
      setStatus("relay", `加密中继 · ${data.onlineCount} 台在线`);
    }
    const names = (data.devices || []).map((d) => d.name).join("、");
    $("deviceInfo").textContent = `目标设备：${names}`;
  } catch {
    setStatus("warn", "网络不可达");
  }
}

async function tryBindFromPairingUrl(rawUrl) {
  const parsed = parsePairingUrl(rawUrl);
  if (!parsed) {
    throw new Error("配对链接格式无效，需要包含 /r/<roomId>#<43位密钥>");
  }
  const cryptoKey = await importRoomKey(parsed.keyBase64url, { extractable: false });
  await savePairing({ roomId: parsed.roomId, cryptoKey });
  state.roomId = parsed.roomId;
  state.cryptoKey = cryptoKey;
}

async function initPairing() {
  // 1. If URL has #<K>, import as non-extractable CryptoKey into IndexedDB BEFORE stripping hash
  const fromUrl = parsePairingUrl(window.location.href);
  if (fromUrl) {
    try {
      const cryptoKey = await importRoomKey(fromUrl.keyBase64url, { extractable: false });
      await savePairing({ roomId: fromUrl.roomId, cryptoKey });
      state.roomId = fromUrl.roomId;
      state.cryptoKey = cryptoKey;
      // Strip #<K> only AFTER IndexedDB persistence succeeded
      window.history.replaceState(null, "", `/r/${fromUrl.roomId}`);
    } catch (err) {
      console.error("Failed to persist pairing key:", err);
    }
  }

  // 2. Otherwise load from IndexedDB
  if (!state.cryptoKey) {
    const saved = await loadPairing();
    if (saved && saved.roomId && saved.cryptoKey) {
      state.roomId = saved.roomId;
      state.cryptoKey = saved.cryptoKey;
    }
  }

  if (!state.cryptoKey) {
    $("pairingPrompt").classList.remove("hidden");
    $("composer").classList.add("hidden");
    setStatus("warn", "未绑定");
    if (isStandalone()) {
      $("pairingReason").textContent =
        "独立应用（主屏幕模式）与浏览器存储相互隔离，当前未找到密钥。请粘贴完整配对链接，或在浏览器中重新扫码后再次绑定。";
    }
    return;
  }

  $("pairingPrompt").classList.add("hidden");
  $("composer").classList.remove("hidden");
  await updateQueueBadge();
  await refreshRoomStatus();
  setInterval(refreshRoomStatus, 10000);
}

async function sendTextPayload(text, createdTs = Date.now(), fromQueueId = null) {
  const msgId = randomId(12);
  const ts = Date.now(); // Transport ts generated at SEND time (inside AAD)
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
      ts,
      iv: encRes.ivBase64url,
      ciphertext: encRes.ciphertextBase64url
    })
  });

  if (res.status === 409 || !res.ok) {
    const errBody = await res.json().catch(() => ({}));
    if (res.status === 409 && !fromQueueId) {
      await enqueueOfflineText({ id: randomId(12), text, createdTs });
      await updateQueueBadge();
      setStatus("warn", "已暂存待补发");
      setFeedback("电脑离线，已暂存本地队列，恢复后点「补发离线队列」", "error");
      return false;
    }
    throw new Error(errBody.code || `HTTP ${res.status}`);
  }

  const out = await res.json();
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
      const ok = await sendTextPayload(item.text, item.createdTs, item.id);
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
  state.busy = true;
  const progressWrap = $("progressWrap");
  const progressFill = $("progressFill");
  const progressText = $("progressText");
  progressWrap.classList.remove("hidden");
  progressFill.style.width = "0%";
  progressText.textContent = "正在计算 SHA-256…";

  await acquireWakeLock();
  try {
    const fileBuf = await file.arrayBuffer();
    const fullSha = await sha256Hex(fileBuf);
    const chunkSize = chooseChunkSize(file.size);
    const totalChunks = Math.max(1, Math.ceil(file.size / chunkSize));
    const fileId = randomId(12);
    const createdTs = Date.now();

    // 1. Send encrypted file-meta
    const metaMsgId = randomId(12);
    const metaTs = Date.now();
    const metaEnc = await encryptJson(
      state.cryptoKey,
      {
        fileId,
        name: file.name || "upload.bin",
        mime: file.type || "application/octet-stream",
        size: file.size,
        chunkSize,
        totalChunks,
        sha256: fullSha,
        createdTs
      },
      {
        roomId: state.roomId,
        msgType: "file-meta",
        msgId: metaMsgId,
        fileId,
        chunkIndex: 0,
        ts: metaTs
      }
    );

    const metaRes = await fetch("/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        v: 1,
        type: "file-meta",
        roomId: state.roomId,
        msgId: metaMsgId,
        fileId,
        ts: metaTs,
        iv: metaEnc.ivBase64url,
        ciphertext: metaEnc.ciphertextBase64url
      })
    });
    if (!metaRes.ok) {
      const e = await metaRes.json().catch(() => ({}));
      throw new Error(e.code || `meta HTTP ${metaRes.status}`);
    }

    // 2. Upload chunks with concurrency = 2 using formalized binary X-* headers
    let completed = 0;
    const queue = Array.from({ length: totalChunks }, (_, i) => i);

    async function worker() {
      while (queue.length > 0) {
        const idx = queue.shift();
        const start = idx * chunkSize;
        const end = Math.min(file.size, start + chunkSize);
        const slice = new Uint8Array(fileBuf.slice(start, end));
        const msgId = randomId(12);
        const ts = Date.now();
        const encChunk = await encryptBytes(state.cryptoKey, slice, {
          roomId: state.roomId,
          msgType: "file-chunk",
          msgId,
          fileId,
          chunkIndex: idx,
          ts
        });

        const res = await fetch("/api/send", {
          method: "POST",
          headers: {
            "Content-Type": "application/octet-stream",
            "X-Envelope-Version": "1",
            "X-Msg-Type": "file-chunk",
            "X-Room-Id": state.roomId,
            "X-Msg-Id": msgId,
            "X-File-Id": fileId,
            "X-Chunk-Index": String(idx),
            "X-Total-Chunks": String(totalChunks),
            "X-Ts": String(ts),
            "X-IV": encChunk.ivBase64url
          },
          body: encChunk.ciphertext
        });
        if (!res.ok) {
          const e = await res.json().catch(() => ({}));
          throw new Error(e.code || `chunk ${idx} HTTP ${res.status}`);
        }
        completed += 1;
        const pct = Math.round((completed / totalChunks) * 100);
        progressFill.style.width = `${pct}%`;
        progressText.textContent = `发送中 ${completed}/${totalChunks} (${pct}%)`;
      }
    }

    await Promise.all([worker(), worker()]);
    setStatus("ok", "文件已发送");
    setFeedback(`已发送 ${file.name}（${totalChunks} 块）`, "ok");
  } catch (err) {
    setFeedback(`文件发送失败：${err.message}`, "error");
  } finally {
    await releaseWakeLock();
    state.busy = false;
    $("fileInput").value = "";
    setTimeout(() => progressWrap.classList.add("hidden"), 2500);
  }
}

$("sendTextBtn").addEventListener("click", () => handleSendText());
$("testSendBtn").addEventListener("click", () => handleSendText("跨端快投配对测试成功 ✅"));
$("retryQueueBtn").addEventListener("click", () => handleRetryQueue());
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
  await clearPairing();
  state.roomId = null;
  state.cryptoKey = null;
  window.history.replaceState(null, "", "/");
  await initPairing();
});

if ("serviceWorker" in navigator) {
  navigator.serviceWorker.register("/sw.js").catch(() => {});
}

initPairing();
