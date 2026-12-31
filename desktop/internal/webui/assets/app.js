import { renderQrSvg } from "./qr.js";

const $ = (id) => document.getElementById(id);
const IS_MAC = /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent || "");
let currentState = null;

if (IS_MAC) {
  const sendInput = $("sendInput");
  if (sendInput) sendInput.placeholder = "输入文字发给其他电脑（⌘↩ 快捷发送）…";
  const clipOpt = document.querySelector('#fileActionSelect option[value="clipboard_file"]');
  if (clipOpt) clipOpt.textContent = "复制文件本体（⌘V 直接贴文件）";
  const autoSpan = $("autostartToggle")?.parentElement?.querySelector("span");
  if (autoSpan) autoSpan.textContent = "登录时自动静默启动进菜单栏";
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
  el.textContent = text;
  el.className = `feedback ${kind}`;
}

function switchTab(name) {
  document.querySelectorAll(".tab").forEach((b) => b.classList.toggle("active", b.dataset.tab === name));
  document.querySelectorAll(".panel").forEach((p) => p.classList.add("hidden"));
  $(`tab-${name}`).classList.remove("hidden");
}

document.querySelectorAll(".tab").forEach((btn) => {
  btn.addEventListener("click", () => switchTab(btn.dataset.tab));
});

const STATUS_MAP = {
  online: "在线 · 端到端加密已就绪",
  connecting: "正在连接中继服务…",
  locked: "本机锁屏（收到内容将暂存）",
  offline: "离线 · 正在自动重连",
  unauthorized: "房间鉴权失败，请重置配对码"
};

function renderState(st) {
  currentState = st;
  const dot = $("statusDot");
  dot.className = `dot ${st.status || "offline"}`;
  $("statusSub").textContent = `${st.deviceName} · ${STATUS_MAP[st.status] || st.status}${st.dnd ? "（免打扰）" : ""}`;

  // Target device selector (exclude self)
  const sel = $("targetSelect");
  const prevVal = sel.value;
  sel.innerHTML = `<option value="">同房间全部其他设备</option>`;
  const peers = (st.devices || []).filter((d) => d.deviceId !== st.deviceId);
  for (const p of peers) {
    const opt = document.createElement("option");
    opt.value = p.deviceId;
    const tag = p.kind === "pwa" ? "📱 " : "💻 ";
    opt.textContent = `${tag}${p.name}${p.status === "locked" ? " (锁屏)" : ""}`;
    sel.appendChild(opt);
  }
  sel.value = prevVal;

  renderIncomingOffers(st.incomingOffers || []);
  renderOutgoingOffers(st.outgoingOffers || []);

  // QR code
  if (st.pairingUrl) {
    try {
      $("qrBox").innerHTML = renderQrSvg(st.pairingUrl);
    } catch {
      $("qrBox").textContent = st.pairingUrl;
    }
  }

  // Online devices list
  const devUl = $("deviceList");
  devUl.innerHTML = "";
  const allDevs = st.devices || [];
  if (allDevs.length === 0) {
    devUl.innerHTML = `<li><span class="meta">当前房间暂无在线设备（请检查中继地址）</span></li>`;
  } else {
    for (const d of allDevs) {
      const li = document.createElement("li");
      const isSelf = d.deviceId === st.deviceId;
      const icon = d.kind === "pwa" ? "📱" : "💻";
      li.innerHTML = `<span>${icon} ${escapeHtml(d.name)}${isSelf ? " (本机)" : ""}</span><span class="meta">${d.status === "locked" ? "锁屏" : "在线"}</span>`;
      devUl.appendChild(li);
    }
  }

  // History list
  const histUl = $("historyList");
  histUl.innerHTML = "";
  const hist = st.history || [];
  if (hist.length === 0) {
    histUl.innerHTML = `<li><span class="meta">暂无收发记录</span></li>`;
  } else {
    for (const h of hist) {
      const li = document.createElement("li");
      const dir = h.direction === "out" ? "发出" : "收到";
      li.innerHTML = `
        <div class="preview" title="${escapeHtml(h.preview)}">[${dir}] ${escapeHtml(h.preview)}</div>
        <button class="link-btn" data-copy-id="${escapeHtml(h.id)}">复制</button>
      `;
      li.querySelector("button").addEventListener("click", async () => {
        try {
          await api("/api/local/copy-history", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ id: h.id })
          });
          setMsg("settingsFeedback", "已重新写入剪贴板", "ok");
        } catch (err) {
          setMsg("settingsFeedback", err.message, "err");
        }
      });
      histUl.appendChild(li);
    }
  }

  // Settings (only fill inputs when not actively focused)
  if (document.activeElement !== $("deviceNameInput")) $("deviceNameInput").value = st.deviceName || "";
  if (document.activeElement !== $("relayUrlInput")) $("relayUrlInput").value = st.relayUrl || "";
  $("fileActionSelect").value = st.fileAction || "clipboard_file";
  $("notifyToggle").checked = Boolean(st.notifyOnReceive);
  $("dndToggle").checked = Boolean(st.dnd);
  $("autostartToggle").checked = Boolean(st.autostart);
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

function renderIncomingOffers(offers) {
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
    li.className = "offer-item";
    let statusLine = "";
    if (o.status === "pending") {
      statusLine = `来自 ${o.senderName || "其他设备"} · ${formatBytes(o.size)} · 剩余 ${formatRemain(o.expiresAt)}`;
    } else if (o.status === "receiving") {
      const pct = o.totalChunks > 0 ? Math.min(100, Math.round((o.receivedChunks / o.totalChunks) * 100)) : 0;
      statusLine = `正在接收 ${pct}% (${o.receivedChunks}/${o.totalChunks}) · ${formatBytes(o.size)}`;
    } else if (o.status === "done") {
      statusLine = `已接收完成 · ${formatBytes(o.size)}`;
    } else if (o.status === "expired") {
      statusLine = `已过期 · ${formatBytes(o.size)}`;
    } else {
      statusLine = `${o.error || "已取消"} · ${formatBytes(o.size)}`;
    }

    const actions = document.createElement("div");
    actions.className = "offer-actions";
    if (o.status === "pending") {
      const acceptBtn = document.createElement("button");
      acceptBtn.className = "btn primary sm";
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
          setMsg("sendFeedback", err.message, "err");
          acceptBtn.disabled = false;
        }
      });
      actions.appendChild(acceptBtn);
    }
    const dismissBtn = document.createElement("button");
    dismissBtn.className = "btn secondary sm";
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

    const info = document.createElement("div");
    info.className = "offer-info";
    info.innerHTML = `<div class="offer-name" title="${escapeHtml(o.name)}">${escapeHtml(o.name)}</div><div class="meta">${escapeHtml(statusLine)}</div>`;
    li.appendChild(info);
    li.appendChild(actions);
    ul.appendChild(li);
  }
}

function renderOutgoingOffers(offers) {
  const card = $("outgoingOffersCard");
  const ul = $("outgoingOffersList");
  const visible = offers.filter((o) => o.status === "active" || o.activeTransfers > 0);
  if (!visible.length) {
    card.classList.add("hidden");
    ul.innerHTML = "";
    return;
  }
  card.classList.remove("hidden");
  ul.innerHTML = "";
  for (const o of visible) {
    const li = document.createElement("li");
    li.className = "offer-item";
    const metaText =
      o.status === "active"
        ? `${formatBytes(o.size)} · 剩余 ${formatRemain(o.expiresAt)} · 传输中 ${o.activeTransfers} / 已领 ${o.completedCount}`
        : `${formatBytes(o.size)} · 已过期（进行中传输 ${o.activeTransfers}）`;
    const info = document.createElement("div");
    info.className = "offer-info";
    info.innerHTML = `<div class="offer-name" title="${escapeHtml(o.name)}">${escapeHtml(o.name)}</div><div class="meta">${escapeHtml(metaText)}</div>`;

    const actions = document.createElement("div");
    actions.className = "offer-actions";
    const cancelBtn = document.createElement("button");
    cancelBtn.className = "btn danger-outline sm";
    cancelBtn.textContent = "取消分享";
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

function escapeHtml(s) {
  return String(s || "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
}

async function refresh() {
  try {
    const st = await api("/api/local/state");
    const firstLoad = !currentState;
    renderState(st);
    // On first launch with no peers yet, highlight Pairing tab for zero-friction setup
    if (firstLoad && (!st.devices || st.devices.length <= 1) && (!st.history || st.history.length === 0)) {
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
  setMsg("sendFeedback", "加密发送中…");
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
  setMsg("sendFeedback", `正在发送文件通知 ${file.name}…`);
  try {
    const fd = new FormData();
    fd.append("file", file);
    fd.append("targetDeviceId", $("targetSelect").value);
    const res = await api("/api/local/send-file", { method: "POST", body: fd });
    setMsg("sendFeedback", `已向 ${res.delivered} 台设备发出通知，等待对方点击「接收」`, "ok");
    await refresh();
  } catch (err) {
    setMsg("sendFeedback", err.message, "err");
  } finally {
    $("filePicker").value = "";
  }
}

$("sendTextBtn").addEventListener("click", sendText);
$("sendInput").addEventListener("keydown", (e) => {
  if ((e.ctrlKey || e.metaKey) && e.key === "Enter") sendText();
});

$("sendClipBtn").addEventListener("click", async () => {
  $("sendClipBtn").disabled = true;
  setMsg("sendFeedback", "正在发送当前剪贴板…");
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

const dropZone = $("dropZone");
dropZone.addEventListener("click", () => $("filePicker").click());
$("filePicker").addEventListener("change", (e) => {
  if (e.target.files?.[0]) sendFile(e.target.files[0]);
});
dropZone.addEventListener("dragover", (e) => {
  e.preventDefault();
  dropZone.classList.add("dragover");
});
dropZone.addEventListener("dragleave", () => dropZone.classList.remove("dragover"));
dropZone.addEventListener("drop", (e) => {
  e.preventDefault();
  dropZone.classList.remove("dragover");
  if (e.dataTransfer?.files?.[0]) sendFile(e.dataTransfer.files[0]);
});

$("openDirBtn").addEventListener("click", () => api("/api/local/open-dir", { method: "POST" }).catch(() => {}));

$("copyPairUrlBtn").addEventListener("click", async () => {
  if (!currentState?.pairingUrl) return;
  await navigator.clipboard.writeText(currentState.pairingUrl);
  setMsg("pairFeedback", "已复制手机配对链接", "ok");
});

$("genInviteBtn").addEventListener("click", async () => {
  try {
    const res = await api("/api/local/invite-desktop", { method: "POST" });
    $("inviteOutput").value = res.inviteCode;
    $("inviteBox").classList.remove("hidden");
    setMsg("pairFeedback", "邀请码包含本机房间凭据，请仅粘贴到你自己的另一台电脑", "ok");
  } catch (err) {
    setMsg("pairFeedback", err.message, "err");
  }
});

$("copyInviteBtn").addEventListener("click", async () => {
  await navigator.clipboard.writeText($("inviteOutput").value);
  setMsg("pairFeedback", "已复制电脑邀请码", "ok");
});

$("joinBtn").addEventListener("click", async () => {
  const code = $("joinInput").value.trim();
  if (!code) return;
  try {
    await api("/api/local/join-desktop", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ inviteCode: code })
    });
    $("joinInput").value = "";
    setMsg("pairFeedback", "已成功加入该电脑房间，正在重连…", "ok");
    setTimeout(refresh, 800);
  } catch (err) {
    setMsg("pairFeedback", err.message, "err");
  }
});

$("rotateRoomBtn").addEventListener("click", async () => {
  if (!confirm("重置配对码后，已绑定的手机和其他电脑需要重新配对，确定继续？")) return;
  try {
    await api("/api/local/rotate-room", { method: "POST" });
    setMsg("pairFeedback", "已生成全新配对码", "ok");
    setTimeout(refresh, 800);
  } catch (err) {
    setMsg("pairFeedback", err.message, "err");
  }
});

$("clearHistoryBtn").addEventListener("click", async () => {
  await api("/api/local/clear-history", { method: "POST" });
  await refresh();
});

$("saveSettingsBtn").addEventListener("click", async () => {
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
    setMsg("settingsFeedback", "设置已保存", "ok");
    setTimeout(refresh, 600);
  } catch (err) {
    setMsg("settingsFeedback", err.message, "err");
  }
});

refresh();
setInterval(() => {
  if (!document.hidden) refresh();
}, 2000);
