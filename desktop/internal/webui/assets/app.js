import { renderQrSvg } from "./qr.js";

const $ = (id) => document.getElementById(id);
let currentState = null;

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
    opt.textContent = `${p.name}${p.status === "locked" ? " (锁屏)" : ""}`;
    sel.appendChild(opt);
  }
  sel.value = prevVal;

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
      li.innerHTML = `<span>${escapeHtml(d.name)}${isSelf ? " (本机)" : ""}</span><span class="meta">${d.status === "locked" ? "锁屏" : "在线"}</span>`;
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
  setMsg("sendFeedback", `正在加密发送 ${file.name}…`);
  try {
    const fd = new FormData();
    fd.append("file", file);
    fd.append("targetDeviceId", $("targetSelect").value);
    const res = await api("/api/local/send-file", { method: "POST", body: fd });
    setMsg("sendFeedback", `已发送 ${file.name} 至 ${res.delivered} 台设备`, "ok");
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
setInterval(refresh, 5000);
