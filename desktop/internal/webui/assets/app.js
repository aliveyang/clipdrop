import { renderQrSvg } from "./qr.js";

const $ = (id) => document.getElementById(id);
const IS_MAC = /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent || "");

const ICONS = {
  bell: `<svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/></svg>`,
  bellOff: `<svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><path d="M8.7 3A6 6 0 0 1 18 8a21.3 21.3 0 0 0 .6 5"/><path d="M17 17H3s3-2 3-9a4.67 4.67 0 0 1 .3-1.7"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/><line x1="2" x2="22" y1="2" y2="22"/></svg>`,
  phone: `<svg class="icon dir-icon" viewBox="0 0 24 24" aria-hidden="true"><rect width="14" height="20" x="5" y="2" rx="2" ry="2"/><line x1="12" x2="12.01" y1="18" y2="18"/></svg>`,
  desktop: `<svg class="icon dir-icon" viewBox="0 0 24 24" aria-hidden="true"><rect width="20" height="14" x="2" y="3" rx="2"/><line x1="8" x2="16" y1="21" y2="21"/><line x1="12" x2="12" y1="17" y2="21"/></svg>`,
  out: `<svg class="icon dir-icon" viewBox="0 0 24 24" aria-hidden="true"><line x1="7" x2="17" y1="17" y2="7"/><polyline points="7 7 17 7 17 17"/></svg>`,
  in: `<svg class="icon dir-icon" viewBox="0 0 24 24" aria-hidden="true"><line x1="17" x2="7" y1="7" y2="17"/><polyline points="17 17 7 17 7 7"/></svg>`
};

let currentState = null;
let activeTab = "send";
let settingsDirty = false;
const renderCache = {
  peers: null,
  incoming: null,
  outgoing: null,
  devices: null,
  history: null,
  qr: null
};

if (IS_MAC) {
  const sendInput = $("sendInput");
  if (sendInput) sendInput.placeholder = "输入文字，或拖入 / 粘贴文件（⌘↩ 发送）";
  const clipOpt = document.querySelector('#fileActionSelect option[value="clipboard_file"]');
  if (clipOpt) clipOpt.textContent = "复制文件本体（⌘V 粘贴）";
  const autoLabel = $("autostartLabel");
  if (autoLabel) autoLabel.textContent = "登录时静默启动";
}

async function api(path, options = {}) {
  const res = await fetch(path, {
    credentials: "same-origin",
    ...options
  });
  const data = await res.json().catch(() => ({ ok: false, error: `HTTP ${res.status}` }));
  if (!res.ok || data.ok === false) {
    throw new Error(data.error || `请求失败 (${res.status})`);
  }
  return data;
}

function setMsg(id, text, kind = "") {
  const el = $(id);
  if (!el) return;
  el.textContent = text;
  el.className = `feedback${el.classList.contains("inline") ? " inline" : ""}${kind ? " " + kind : ""}`;
}

function setActiveTabMsg(text, kind = "") {
  const map = { send: "sendFeedback", pair: "pairFeedback", settings: "settingsFeedback" };
  setMsg(map[activeTab] || "sendFeedback", text, kind);
}

function flashButtonLabel(btn, nextLabel, duration = 1400) {
  if (!btn) return;
  if (!btn.dataset.origLabel) btn.dataset.origLabel = btn.textContent;
  btn.textContent = nextLabel;
  clearTimeout(btn._flashTimer);
  btn._flashTimer = setTimeout(() => {
    btn.textContent = btn.dataset.origLabel || "";
  }, duration);
}

const VALID_TABS = new Set(["send", "pair", "settings"]);

function switchTab(name, updateHash = true) {
  const tab = VALID_TABS.has(name) ? name : "send";
  activeTab = tab;
  document.querySelectorAll(".tab").forEach((b) => {
    const active = b.dataset.tab === tab;
    b.classList.toggle("active", active);
    b.setAttribute("aria-selected", String(active));
  });
  document.querySelectorAll(".panel").forEach((p) => p.classList.add("hidden"));
  $(`tab-${tab}`).classList.remove("hidden");
  if (updateHash && window.location.hash !== `#${tab}`) {
    window.history.replaceState(null, "", `#${tab}`);
  }
}

document.querySelectorAll(".tab").forEach((btn) => {
  btn.addEventListener("click", () => switchTab(btn.dataset.tab));
});

window.addEventListener("hashchange", () => {
  const h = window.location.hash.slice(1);
  if (VALID_TABS.has(h)) switchTab(h, false);
});

const initialHash = window.location.hash.slice(1);
if (VALID_TABS.has(initialHash)) {
  switchTab(initialHash, false);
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

function escapeHtml(s) {
  return String(s || "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
}

function formatStatusLabel(st, peerCount) {
  if (st.status === "unauthorized") return "鉴权失效";
  if (st.status === "offline") return "离线";
  if (st.status === "connecting") return "连接中…";
  if (st.dnd) return "免打扰";
  if (st.status === "locked") return "已锁屏";
  return peerCount > 0 ? `在线 · ${peerCount} 台` : "在线";
}

function formatStatusDot(st) {
  if (st.status === "unauthorized" || st.status === "offline") return st.status;
  if (st.status === "connecting") return "connecting";
  if (st.dnd) return "locked";
  return st.status || "offline";
}

function updateDndQuickButton(dnd) {
  const btn = $("dndQuickBtn");
  if (!btn) return;
  btn.classList.toggle("active", Boolean(dnd));
  btn.setAttribute("aria-pressed", String(Boolean(dnd)));
  btn.title = dnd ? "已开启免打扰（点击恢复）" : "开启免打扰";
  btn.innerHTML = dnd ? ICONS.bellOff : ICONS.bell;
}

function renderState(st) {
  currentState = st;
  const allDevs = st.devices || [];
  const peers = allDevs.filter((d) => d.deviceId !== st.deviceId);

  const dot = $("statusDot");
  dot.className = `dot ${formatStatusDot(st)}`;
  $("statusSub").textContent = formatStatusLabel(st, peers.length);
  updateDndQuickButton(st.dnd);

  // Target selector (only rebuild when peer list changes)
  const peersSig = peers.map((p) => `${p.deviceId}:${p.name}:${p.status}`).join("|");
  if (peersSig !== renderCache.peers) {
    renderCache.peers = peersSig;
    const sel = $("targetSelect");
    const prevVal = sel.value;
    sel.innerHTML = `<option value="">全部设备</option>`;
    for (const p of peers) {
      const opt = document.createElement("option");
      opt.value = p.deviceId;
      opt.textContent = p.status === "locked" ? `${p.name} (锁屏)` : p.name;
      sel.appendChild(opt);
    }
    sel.value = peers.some((p) => p.deviceId === prevVal) ? prevVal : "";
  }

  renderIncomingOffers(st.incomingOffers || []);
  renderOutgoingOffers(st.outgoingOffers || []);

  // QR code (only render when pairingUrl changes)
  if (st.pairingUrl && st.pairingUrl !== renderCache.qr) {
    renderCache.qr = st.pairingUrl;
    try {
      $("qrBox").innerHTML = renderQrSvg(st.pairingUrl);
    } catch {
      $("qrBox").textContent = st.pairingUrl;
    }
  }

  renderDevices(allDevs, st.deviceId);
  renderHistory(st.history || []);

  // Settings (do not overwrite unsaved user edits during 2s background polling)
  if (!settingsDirty) {
    if (document.activeElement !== $("deviceNameInput")) $("deviceNameInput").value = st.deviceName || "";
    if (document.activeElement !== $("relayUrlInput")) $("relayUrlInput").value = st.relayUrl || "";
    if (document.activeElement !== $("fileActionSelect")) $("fileActionSelect").value = st.fileAction || "clipboard_file";
    $("notifyToggle").checked = Boolean(st.notifyOnReceive);
    $("dndToggle").checked = Boolean(st.dnd);
    $("autostartToggle").checked = Boolean(st.autostart);
  }
}

function renderDevices(allDevs, selfId) {
  const sig = allDevs.map((d) => `${d.deviceId}:${d.name}:${d.kind}:${d.status}`).join("|");
  if (sig === renderCache.devices) return;
  renderCache.devices = sig;

  $("deviceCount").textContent = allDevs.length ? `${allDevs.length} 台` : "";
  const devUl = $("deviceList");
  devUl.innerHTML = "";
  if (allDevs.length === 0) {
    devUl.innerHTML = `<li class="empty-row">暂无在线设备，请检查中继地址</li>`;
    return;
  }
  for (const d of allDevs) {
    const li = document.createElement("li");
    li.className = "row-item";
    const isSelf = d.deviceId === selfId;
    const icon = d.kind === "pwa" ? ICONS.phone : ICONS.desktop;
    const statusText = d.status === "locked" ? "锁屏" : "在线";
    li.innerHTML = `
      <div class="row-line">
        ${icon}
        <span class="row-title">${escapeHtml(d.name)}${isSelf ? " · 本机" : ""}</span>
      </div>
      <span class="row-meta">${statusText}</span>
    `;
    devUl.appendChild(li);
  }
}

function renderHistory(hist) {
  const sig = hist.map((h) => `${h.id}:${h.direction}:${h.preview}`).join("|");
  if (sig === renderCache.history) return;
  renderCache.history = sig;

  const histUl = $("historyList");
  histUl.innerHTML = "";
  $("clearHistoryBtn").classList.toggle("hidden", hist.length === 0);
  if (hist.length === 0) {
    histUl.innerHTML = `<li class="empty-row">暂无记录</li>`;
    return;
  }
  for (const h of hist) {
    const li = document.createElement("li");
    li.className = "row-item clickable";
    const icon = h.direction === "out" ? ICONS.out : ICONS.in;
    const dirLabel = h.direction === "out" ? "发出" : "收到";
    li.innerHTML = `
      <div class="row-line" style="min-width:0;flex:1;">
        <span class="row-icon" title="${dirLabel}">${icon}</span>
        <span class="row-title" title="${escapeHtml(h.preview)}">${escapeHtml(h.preview)}</span>
      </div>
      <div class="row-actions">
        <button class="btn ghost sm" type="button">复制</button>
      </div>
    `;
    const copyBtn = li.querySelector("button");
    const doCopy = async () => {
      try {
        await api("/api/local/copy-history", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ id: h.id })
        });
        flashButtonLabel(copyBtn, "已复制");
      } catch (err) {
        setMsg("settingsFeedback", err.message, "err");
      }
    };
    copyBtn.addEventListener("click", (e) => {
      e.stopPropagation();
      doCopy();
    });
    li.addEventListener("click", () => {
      if (window.getSelection()?.toString().trim()) return;
      doCopy();
    });
    histUl.appendChild(li);
  }
}

function renderIncomingOffers(offers) {
  const sig = offers
    .map((o) => `${o.fileId}:${o.status}:${o.receivedChunks}/${o.totalChunks}:${o.error || ""}`)
    .join("|");
  if (sig === renderCache.incoming) return;
  renderCache.incoming = sig;

  const card = $("incomingOffersCard");
  const ul = $("incomingOffersList");
  if (!offers.length) {
    card.classList.add("hidden");
    ul.innerHTML = "";
    return;
  }
  card.classList.remove("hidden");
  ul.innerHTML = "";

  for (const o of offers) {
    const li = document.createElement("li");
    li.className = "row-item";

    const info = document.createElement("div");
    info.className = "row-main";

    const title = document.createElement("div");
    title.className = "row-title";
    title.textContent = o.name;
    title.title = o.name;

    const meta = document.createElement("div");
    meta.className = "row-meta";

    let pct = -1;
    if (o.status === "pending") {
      meta.append(`${o.senderName || "其他设备"} · ${formatBytes(o.size)} · `);
      const cd = document.createElement("span");
      cd.dataset.countdown = String(o.expiresAt);
      cd.textContent = formatRemain(o.expiresAt);
      meta.append(cd);
    } else if (o.status === "accepting" || o.status === "receiving") {
      pct = o.totalChunks > 0 ? Math.min(100, Math.round((o.receivedChunks / o.totalChunks) * 100)) : 0;
      meta.textContent = o.status === "accepting" ? `准备接收… · ${formatBytes(o.size)}` : `接收中 ${pct}% · ${formatBytes(o.size)}`;
    } else if (o.status === "done") {
      meta.textContent = `已保存 · ${formatBytes(o.size)}`;
    } else if (o.status === "expired") {
      meta.textContent = `已过期 · ${formatBytes(o.size)}`;
    } else {
      meta.textContent = `${o.error || "已取消"} · ${formatBytes(o.size)}`;
    }

    info.appendChild(title);
    info.appendChild(meta);

    if (pct >= 0) {
      const track = document.createElement("div");
      track.className = "progress-track";
      const fill = document.createElement("div");
      fill.className = "progress-fill";
      fill.style.width = `${pct}%`;
      track.appendChild(fill);
      info.appendChild(track);
    }

    const actions = document.createElement("div");
    actions.className = "row-actions";
    if (o.status === "pending") {
      const acceptBtn = document.createElement("button");
      acceptBtn.className = "btn primary sm";
      acceptBtn.type = "button";
      acceptBtn.textContent = "接收";
      acceptBtn.addEventListener("click", async () => {
        acceptBtn.disabled = true;
        try {
          await api("/api/local/accept-file", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ fileId: o.fileId })
          });
          await refresh();
        } catch (err) {
          setActiveTabMsg(err.message, "err");
          acceptBtn.disabled = false;
        }
      });
      actions.appendChild(acceptBtn);
    }
    const dismissBtn = document.createElement("button");
    dismissBtn.className = "btn ghost sm";
    dismissBtn.type = "button";
    dismissBtn.textContent = o.status === "pending" ? "忽略" : "关闭";
    dismissBtn.addEventListener("click", async () => {
      await api("/api/local/dismiss-file", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ fileId: o.fileId })
      }).catch(() => {});
      await refresh();
    });
    actions.appendChild(dismissBtn);

    li.appendChild(info);
    li.appendChild(actions);
    ul.appendChild(li);
  }
}

function renderOutgoingOffers(offers) {
  const visible = offers.filter((o) => o.status === "active" || o.activeTransfers > 0);
  const sig = visible
    .map((o) => `${o.fileId}:${o.status}:${o.activeTransfers}:${o.completedCount}`)
    .join("|");
  if (sig === renderCache.outgoing) return;
  renderCache.outgoing = sig;

  const card = $("outgoingOffersCard");
  const ul = $("outgoingOffersList");
  if (!visible.length) {
    card.classList.add("hidden");
    ul.innerHTML = "";
    return;
  }
  card.classList.remove("hidden");
  ul.innerHTML = "";

  for (const o of visible) {
    const li = document.createElement("li");
    li.className = "row-item";

    const info = document.createElement("div");
    info.className = "row-main";

    const title = document.createElement("div");
    title.className = "row-title";
    title.textContent = o.name;
    title.title = o.name;

    const meta = document.createElement("div");
    meta.className = "row-meta";
    if (o.status === "active") {
      meta.append(`${formatBytes(o.size)} · `);
      const cd = document.createElement("span");
      cd.dataset.countdown = String(o.expiresAt);
      cd.textContent = formatRemain(o.expiresAt);
      meta.append(cd);
      const extra = [];
      if (o.activeTransfers > 0) extra.push(`传输中 ${o.activeTransfers}`);
      if (o.completedCount > 0) extra.push(`已领 ${o.completedCount}`);
      if (extra.length) meta.append(` · ${extra.join(" / ")}`);
    } else {
      meta.textContent = `${formatBytes(o.size)} · 传输中 ${o.activeTransfers}`;
    }

    info.appendChild(title);
    info.appendChild(meta);

    const actions = document.createElement("div");
    actions.className = "row-actions";
    const cancelBtn = document.createElement("button");
    cancelBtn.className = "btn text-danger sm";
    cancelBtn.type = "button";
    cancelBtn.textContent = "取消";
    cancelBtn.addEventListener("click", async () => {
      cancelBtn.disabled = true;
      try {
        await api("/api/local/cancel-offer", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ fileId: o.fileId })
        });
        await refresh();
      } catch (err) {
        setMsg("sendFeedback", err.message, "err");
        cancelBtn.disabled = false;
      }
    });
    actions.appendChild(cancelBtn);

    li.appendChild(info);
    li.appendChild(actions);
    ul.appendChild(li);
  }
}

function tickCountdowns() {
  for (const el of document.querySelectorAll("[data-countdown]")) {
    const exp = Number(el.dataset.countdown);
    el.textContent = formatRemain(exp);
  }
}

async function refresh() {
  try {
    const st = await api("/api/local/state");
    const firstLoad = !currentState;
    renderState(st);
    if (
      firstLoad &&
      !VALID_TABS.has(window.location.hash.slice(1)) &&
      (!st.devices || st.devices.length <= 1) &&
      (!st.history || st.history.length === 0)
    ) {
      switchTab("pair");
    }
  } catch (err) {
    $("statusSub").textContent = err.message;
  }
}

async function sendText() {
  const text = $("sendInput").value;
  if (!text.trim()) return;
  $("sendTextBtn").disabled = true;
  setMsg("sendFeedback", "发送中…");
  try {
    const res = await api("/api/local/send-text", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ text, targetDeviceId: $("targetSelect").value })
    });
    $("sendInput").value = "";
    setMsg("sendFeedback", `已送达 ${res.delivered} 台设备`, "ok");
    await refresh();
  } catch (err) {
    setMsg("sendFeedback", err.message, "err");
  } finally {
    $("sendTextBtn").disabled = false;
  }
}

async function sendFile(file) {
  if (!file) return;
  setMsg("sendFeedback", `正在分享 ${file.name}…`);
  try {
    const fd = new FormData();
    fd.append("file", file);
    fd.append("targetDeviceId", $("targetSelect").value);
    const res = await api("/api/local/send-file", { method: "POST", body: fd });
    setMsg("sendFeedback", `已通知 ${res.delivered} 台设备，等待对方接收`, "ok");
    await refresh();
  } catch (err) {
    setMsg("sendFeedback", err.message, "err");
  } finally {
    $("filePicker").value = "";
  }
}

$("sendTextBtn").addEventListener("click", sendText);
$("sendInput").addEventListener("keydown", (e) => {
  if ((e.ctrlKey || e.metaKey) && e.key === "Enter") {
    e.preventDefault();
    sendText();
  }
});
$("sendInput").addEventListener("paste", (e) => {
  const file = e.clipboardData?.files?.[0];
  if (file) {
    e.preventDefault();
    sendFile(file);
  }
});

$("sendClipBtn").addEventListener("click", async () => {
  $("sendClipBtn").disabled = true;
  setMsg("sendFeedback", "正在发送剪贴板…");
  try {
    const res = await api("/api/local/send-clipboard", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ targetDeviceId: $("targetSelect").value })
    });
    setMsg("sendFeedback", `剪贴板已送达 ${res.delivered} 台设备`, "ok");
    await refresh();
  } catch (err) {
    setMsg("sendFeedback", err.message, "err");
  } finally {
    $("sendClipBtn").disabled = false;
  }
});

$("pickFileBtn").addEventListener("click", () => $("filePicker").click());
$("filePicker").addEventListener("change", (e) => {
  if (e.target.files?.[0]) sendFile(e.target.files[0]);
});

const composer = $("composer");
let dragDepth = 0;
composer.addEventListener("dragenter", (e) => {
  if (e.dataTransfer?.types?.includes("Files")) {
    e.preventDefault();
    dragDepth += 1;
    composer.classList.add("dragover");
  }
});
composer.addEventListener("dragover", (e) => {
  if (e.dataTransfer?.types?.includes("Files")) {
    e.preventDefault();
  }
});
composer.addEventListener("dragleave", () => {
  dragDepth = Math.max(0, dragDepth - 1);
  if (dragDepth === 0) composer.classList.remove("dragover");
});
composer.addEventListener("drop", (e) => {
  e.preventDefault();
  dragDepth = 0;
  composer.classList.remove("dragover");
  if (e.dataTransfer?.files?.[0]) sendFile(e.dataTransfer.files[0]);
});

$("dndQuickBtn").addEventListener("click", async () => {
  if (!currentState) return;
  const next = !currentState.dnd;
  $("dndQuickBtn").disabled = true;
  try {
    await api("/api/local/settings", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ dnd: next })
    });
    $("dndToggle").checked = next;
    await refresh();
  } catch (err) {
    setActiveTabMsg(err.message, "err");
  } finally {
    $("dndQuickBtn").disabled = false;
  }
});

$("openDirBtn").addEventListener("click", () => api("/api/local/open-dir", { method: "POST" }).catch(() => {}));

$("copyPairUrlBtn").addEventListener("click", async () => {
  if (!currentState?.pairingUrl) return;
  try {
    await navigator.clipboard.writeText(currentState.pairingUrl);
    flashButtonLabel($("copyPairUrlBtn"), "已复制");
  } catch {
    setMsg("pairFeedback", "复制失败，请手动复制", "err");
  }
});

$("genInviteBtn").addEventListener("click", async () => {
  try {
    const res = await api("/api/local/invite-desktop", { method: "POST" });
    $("inviteOutput").value = res.inviteCode;
    $("inviteBox").classList.remove("hidden");
    setMsg("pairFeedback", "邀请码包含房间凭据，请仅粘贴到你的另一台电脑", "ok");
  } catch (err) {
    setMsg("pairFeedback", err.message, "err");
  }
});

$("copyInviteBtn").addEventListener("click", async () => {
  try {
    await navigator.clipboard.writeText($("inviteOutput").value);
    flashButtonLabel($("copyInviteBtn"), "已复制");
  } catch {
    setMsg("pairFeedback", "复制失败，请手动复制", "err");
  }
});

$("joinBtn").addEventListener("click", async () => {
  const code = $("joinInput").value.trim();
  if (!code) return;
  $("joinBtn").disabled = true;
  try {
    await api("/api/local/join-desktop", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ inviteCode: code })
    });
    $("joinInput").value = "";
    setMsg("pairFeedback", "已加入房间，正在重连…", "ok");
    setTimeout(refresh, 800);
  } catch (err) {
    setMsg("pairFeedback", err.message, "err");
  } finally {
    $("joinBtn").disabled = false;
  }
});

$("rotateRoomBtn").addEventListener("click", async () => {
  if (!confirm("重置后，已绑定的手机和其他电脑需要重新配对，确定继续？")) return;
  try {
    await api("/api/local/rotate-room", { method: "POST" });
    setMsg("pairFeedback", "已生成新配对码", "ok");
    setTimeout(refresh, 800);
  } catch (err) {
    setMsg("pairFeedback", err.message, "err");
  }
});

$("clearHistoryBtn").addEventListener("click", async () => {
  try {
    await api("/api/local/clear-history", { method: "POST" });
    await refresh();
  } catch (err) {
    setMsg("settingsFeedback", err.message, "err");
  }
});

for (const el of $("settingsForm").querySelectorAll("input, select")) {
  el.addEventListener("input", () => {
    settingsDirty = true;
  });
  el.addEventListener("change", () => {
    settingsDirty = true;
  });
}

$("settingsForm").addEventListener("submit", async (e) => {
  e.preventDefault();
  $("saveSettingsBtn").disabled = true;
  try {
    await api("/api/local/settings", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        deviceName: $("deviceNameInput").value,
        relayUrl: $("relayUrlInput").value,
        fileAction: $("fileActionSelect").value,
        notifyOnReceive: $("notifyToggle").checked,
        dnd: $("dndToggle").checked,
        autostart: $("autostartToggle").checked
      })
    });
    settingsDirty = false;
    setMsg("settingsFeedback", "已保存", "ok");
    setTimeout(refresh, 600);
  } catch (err) {
    setMsg("settingsFeedback", err.message, "err");
  } finally {
    $("saveSettingsBtn").disabled = false;
  }
});

refresh();
setInterval(() => {
  if (!document.hidden) refresh();
}, 2000);
setInterval(() => {
  if (!document.hidden) tickCountdowns();
}, 1000);
