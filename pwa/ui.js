import { OFFER_STATUS } from "./transfer-fsm.js";
import { extractSafeHttpUrl, sanitizeDisplayFilename } from "./peer-utils.js";

export const $ = (id) => document.getElementById(id);

export function formatBytes(n) {
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  if (n >= 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${n || 0} B`;
}

export function formatRemain(expiresAt) {
  const sec = Math.max(0, Math.ceil((expiresAt - Date.now()) / 1000));
  const m = Math.floor(sec / 60);
  const s = sec % 60;
  return `${m}:${String(s).padStart(2, "0")}`;
}

export function setStatus(kind, text) {
  const dot = $("statusDot");
  dot.className = `dot ${kind}`;
  $("statusText").textContent = text;
}

export function setFeedback(text, kind = "") {
  const el = $("feedback");
  el.className = `feedback${kind ? " " + kind : ""}`;
  el.textContent = text;
}

export function flashButtonLabel(btn, nextLabel, duration = 1400) {
  if (!btn) return;
  if (!btn.dataset.origLabel) btn.dataset.origLabel = btn.textContent;
  btn.textContent = nextLabel;
  clearTimeout(btn._flashTimer);
  btn._flashTimer = setTimeout(() => {
    btn.textContent = btn.dataset.origLabel || "";
  }, duration);
}

export function renderIncomingOffers(store, { onAccept, onDismiss }) {
  const card = $("incomingOffersCard");
  const ul = $("incomingOffersList");
  const items = [...store.incoming.values()].sort((a, b) => (b.createdTs || 0) - (a.createdTs || 0));
  if (!items.length) {
    card.classList.add("hidden");
    ul.innerHTML = "";
    return;
  }
  card.classList.remove("hidden");
  ul.innerHTML = "";
  const now = Date.now();

  for (const o of items) {
    if (o.status === OFFER_STATUS.PENDING && now > o.expiresAt) o.status = OFFER_STATUS.EXPIRED;
    const li = document.createElement("li");
    li.className = "row-item";

    const info = document.createElement("div");
    info.className = "row-main";

    const safeName = sanitizeDisplayFilename(o.name);
    const title = document.createElement("div");
    title.className = "row-title";
    title.textContent = safeName;
    title.title = safeName;

    const meta = document.createElement("div");
    meta.className = "row-meta";

    let pct = -1;
    if (o.status === OFFER_STATUS.PENDING) {
      meta.append(`${o.senderName || "其他设备"} · ${formatBytes(o.size)} · `);
      const cd = document.createElement("span");
      cd.dataset.countdown = String(o.expiresAt);
      cd.textContent = formatRemain(o.expiresAt);
      meta.append(cd);
    } else if (o.status === OFFER_STATUS.ACCEPTING || o.status === OFFER_STATUS.RECEIVING) {
      pct = o.totalChunks > 0 ? Math.min(100, Math.round((o.receivedChunks / o.totalChunks) * 100)) : 0;
      meta.textContent = `接收中 ${pct}% · ${formatBytes(o.size)}`;
    } else if (o.status === OFFER_STATUS.DONE) {
      meta.textContent = `已保存 · ${formatBytes(o.size)}`;
    } else if (o.status === OFFER_STATUS.EXPIRED) {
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
    if (o.status === OFFER_STATUS.PENDING) {
      const acceptBtn = document.createElement("button");
      acceptBtn.className = "btn primary sm";
      acceptBtn.type = "button";
      acceptBtn.textContent = "接收";
      acceptBtn.addEventListener("click", () => onAccept(o.fileId));
      actions.appendChild(acceptBtn);
    }
    const dismissBtn = document.createElement("button");
    dismissBtn.className = "btn ghost sm";
    dismissBtn.type = "button";
    dismissBtn.textContent = o.status === OFFER_STATUS.PENDING ? "忽略" : "关闭";
    dismissBtn.addEventListener("click", () => onDismiss(o.fileId));
    actions.appendChild(dismissBtn);

    li.appendChild(info);
    li.appendChild(actions);
    ul.appendChild(li);
  }
}

export function renderOutgoingOffers(store, { onCancel }) {
  const card = $("outgoingOffersCard");
  const ul = $("outgoingOffersList");
  const now = Date.now();
  const visible = [...store.outgoing.values()]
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
    li.className = "row-item";
    const active = !st.cancelled && now <= st.meta.expiresAt;

    const info = document.createElement("div");
    info.className = "row-main";

    const title = document.createElement("div");
    title.className = "row-title";
    title.textContent = st.meta.name;
    title.title = st.meta.name;

    const meta = document.createElement("div");
    meta.className = "row-meta";

    let pct = -1;
    if (st.progress.size > 0) {
      const progresses = [...st.progress.values()];
      const sumCompleted = progresses.reduce((acc, p) => acc + p.completed, 0);
      const sumTotal = progresses.reduce((acc, p) => acc + p.total, 0) || 1;
      pct = Math.min(100, Math.round((sumCompleted / sumTotal) * 100));
    }

    if (active) {
      meta.append(`${formatBytes(st.meta.size)} · `);
      const cd = document.createElement("span");
      cd.dataset.countdown = String(st.meta.expiresAt);
      cd.textContent = formatRemain(st.meta.expiresAt);
      meta.append(cd);
      const extra = [];
      if (pct >= 0) extra.push(`传输中 ${pct}%`);
      else if (st.activeTransfers > 0) extra.push(`传输中 ${st.activeTransfers}`);
      if (st.completedCount > 0) extra.push(`已领 ${st.completedCount}`);
      if (extra.length) meta.append(` · ${extra.join(" / ")}`);
    } else {
      meta.textContent = `${formatBytes(st.meta.size)} · 传输中 ${pct >= 0 ? pct + "%" : st.activeTransfers}`;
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
    const cancelBtn = document.createElement("button");
    cancelBtn.className = "btn text-danger sm";
    cancelBtn.type = "button";
    cancelBtn.textContent = "取消";
    cancelBtn.addEventListener("click", () => onCancel(st.meta.fileId));
    actions.appendChild(cancelBtn);

    li.appendChild(info);
    li.appendChild(actions);
    ul.appendChild(li);
  }
}

/**
 * Lightweight 1s countdown updater — mutates only [data-countdown] spans without
 * rebuilding DOM lists or breaking button clicks.
 */
export function tickCountdowns(store, rerenderIncoming, rerenderOutgoing) {
  const now = Date.now();
  if (store.expirePendingIncoming(now)) {
    rerenderIncoming();
  }
  let outgoingExpiredJustNow = false;
  for (const el of document.querySelectorAll("[data-countdown]")) {
    const exp = Number(el.dataset.countdown);
    if (now > exp) {
      outgoingExpiredJustNow = true;
    } else {
      el.textContent = formatRemain(exp);
    }
  }
  if (outgoingExpiredJustNow) {
    rerenderOutgoing();
  }
}

export function renderReceivedTexts(receivedTexts) {
  const card = $("receivedTextsCard");
  const ul = $("receivedTextsList");
  if (!receivedTexts.length) {
    card.classList.add("hidden");
    ul.innerHTML = "";
    return;
  }
  card.classList.remove("hidden");
  ul.innerHTML = "";
  for (const item of receivedTexts) {
    const li = document.createElement("li");
    li.className = "row-item clickable";

    const info = document.createElement("div");
    info.className = "row-main";
    const body = document.createElement("div");
    body.className = "row-text";
    body.textContent = item.text;
    const meta = document.createElement("div");
    meta.className = "row-meta";
    meta.textContent = new Date(item.ts).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
    info.appendChild(body);
    info.appendChild(meta);

    const actions = document.createElement("div");
    actions.className = "row-actions";
    const copyBtn = document.createElement("button");
    copyBtn.className = "btn ghost sm";
    copyBtn.type = "button";
    copyBtn.textContent = "复制";

    const doCopy = async () => {
      try {
        await navigator.clipboard.writeText(item.text);
        flashButtonLabel(copyBtn, "已复制");
      } catch {
        setFeedback("浏览器未允许写入剪贴板，请长按文本复制", "error");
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

    const safeUrl = extractSafeHttpUrl(item.text);
    if (safeUrl) {
      const openLink = document.createElement("a");
      openLink.className = "btn ghost sm";
      openLink.href = safeUrl;
      openLink.target = "_blank";
      openLink.rel = "noopener noreferrer";
      openLink.textContent = "打开链接";
      openLink.addEventListener("click", (e) => e.stopPropagation());
      actions.appendChild(openLink);
    }
    actions.appendChild(copyBtn);
    li.appendChild(info);
    li.appendChild(actions);
    ul.appendChild(li);
  }
}
