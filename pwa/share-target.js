/**
 * Pure Web Share Target helpers shared by the PWA and Node.js unit tests.
 */

export const SHARE_DB_NAME = "clipdrop-share-v1";
export const SHARE_STORE_NAME = "pending";
export const SHARE_KEY = "latest";
export const SHARE_TTL_MS = 10 * 60 * 1000;

/**
 * Joins shared title, text, and url cleanly while deduplicating identical values
 * (Android share sheets often duplicate the URL inside `text`).
 */
export function formatSharedText({ title = "", text = "", url = "" } = {}) {
  const parts = [];
  for (const raw of [title, text, url]) {
    const val = typeof raw === "string" ? raw.trim() : "";
    if (!val) continue;
    if (parts.some((p) => p === val || p.includes(val))) continue;
    parts.push(val);
  }
  return parts.join("\n");
}

/**
 * Validates and extracts a non-expired share handoff record.
 */
export function normalizeShareRecord(record, nowTs = Date.now()) {
  if (!record || typeof record !== "object") return null;
  if (typeof record.expiresAt === "number" && nowTs > record.expiresAt) return null;
  const text = formatSharedText({
    title: record.title,
    text: record.text,
    url: record.url
  });
  const files = Array.isArray(record.files)
    ? record.files.filter((f) => f && typeof f === "object" && "size" in f)
    : [];
  if (!text && files.length === 0) return null;
  return { text, files };
}

function openShareDb() {
  return new Promise((resolve, reject) => {
    const req = indexedDB.open(SHARE_DB_NAME, 1);
    req.onupgradeneeded = () => {
      const db = req.result;
      if (!db.objectStoreNames.contains(SHARE_STORE_NAME)) {
        db.createObjectStore(SHARE_STORE_NAME);
      }
    };
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  });
}

/**
 * Reads and immediately deletes the pending share handoff payload from IndexedDB.
 */
export async function consumePendingShare() {
  if (typeof indexedDB === "undefined") return null;
  let db;
  try {
    db = await openShareDb();
  } catch {
    return null;
  }
  try {
    const record = await new Promise((resolve, reject) => {
      const tx = db.transaction(SHARE_STORE_NAME, "readwrite");
      const store = tx.objectStore(SHARE_STORE_NAME);
      const getReq = store.get(SHARE_KEY);
      let value = null;
      getReq.onsuccess = () => {
        value = getReq.result || null;
        store.delete(SHARE_KEY);
      };
      getReq.onerror = () => reject(getReq.error);
      tx.oncomplete = () => resolve(value);
      tx.onerror = () => reject(tx.error);
    });
    return normalizeShareRecord(record);
  } catch {
    return null;
  } finally {
    db.close();
  }
}
