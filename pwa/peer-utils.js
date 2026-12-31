/**
 * DOM-free helpers for symmetric PWA-as-a-peer UI and safety checks.
 */

const RE_CTRL_BIDI = /[\x00-\x1f\x7f\u200e\u200f\u202a-\u202e\u2066-\u2069]/g;

/**
 * Excludes the current device from a relay /api/room/status device list.
 */
export function filterPeersExcludingSelf(devices, selfDeviceId) {
  if (!Array.isArray(devices)) return [];
  return devices.filter((d) => d && d.deviceId && d.deviceId !== selfDeviceId);
}

/**
 * Formats a concise human-readable peer label distinguishing PC vs Phone.
 */
export function formatPeerLabel(peer) {
  const kindTag = peer?.kind === "pwa" ? "手机" : "电脑";
  const baseName = sanitizeDisplayFilename(peer?.name || (peer?.kind === "pwa" ? "手机网页端" : "Desktop"));
  const lockSuffix = peer?.status === "locked" ? " · 锁屏" : "";
  return `[${kindTag}] ${baseName}${lockSuffix}`;
}

/**
 * Returns a trimmed safe http/https URL if `text` is a single safe URL, otherwise "".
 * Rejects javascript:, data:, file:, vbscript:, etc.
 */
export function extractSafeHttpUrl(text) {
  if (typeof text !== "string") return "";
  const trimmed = text.trim();
  if (!trimmed || /\s/.test(trimmed)) return "";
  let parsed;
  try {
    parsed = new URL(trimmed);
  } catch {
    return "";
  }
  if (parsed.protocol !== "https:" && parsed.protocol !== "http:") {
    return "";
  }
  return parsed.href;
}

/**
 * Strips path separators and bidirectional/control characters for safe UI display.
 */
export function sanitizeDisplayFilename(name) {
  if (typeof name !== "string") return "file";
  const base = name.replace(/\\/g, "/").split("/").pop() || "";
  const cleaned = base.replace(RE_CTRL_BIDI, "").trim();
  return cleaned || "file";
}
