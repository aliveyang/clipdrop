const DB_NAME = "clipdrop-pwa-v1";
const DB_VERSION = 1;
const STORE_PAIRING = "pairing";
const STORE_QUEUE = "offlineQueue";
const MAX_QUEUE_ITEMS = 20;
const QUEUE_TTL_MS = 24 * 3600 * 1000;

let dbPromise = null;

function openDb() {
  if (dbPromise) return dbPromise;
  dbPromise = new Promise((resolve, reject) => {
    const req = indexedDB.open(DB_NAME, DB_VERSION);
    req.onupgradeneeded = () => {
      const db = req.result;
      if (!db.objectStoreNames.contains(STORE_PAIRING)) {
        db.createObjectStore(STORE_PAIRING, { keyPath: "id" });
      }
      if (!db.objectStoreNames.contains(STORE_QUEUE)) {
        db.createObjectStore(STORE_QUEUE, { keyPath: "id" });
      }
    };
    req.onsuccess = () => {
      const db = req.result;
      db.onclose = () => {
        dbPromise = null;
      };
      resolve(db);
    };
    req.onerror = () => {
      dbPromise = null;
      reject(req.error);
    };
  });
  return dbPromise;
}

export async function savePairing({ roomId, cryptoKey, pwaAuthToken, deviceId, deviceName }) {
  const db = await openDb();
  return new Promise((resolve, reject) => {
    const tx = db.transaction(STORE_PAIRING, "readwrite");
    // Store the non-extractable CryptoKey directly via structured clone in IndexedDB
    tx.objectStore(STORE_PAIRING).put({
      id: "active",
      roomId,
      cryptoKey,
      pwaAuthToken,
      deviceId,
      deviceName,
      pairedAt: Date.now()
    });
    tx.oncomplete = () => resolve();
    tx.onerror = () => reject(tx.error);
  });
}

export async function loadPairing() {
  const db = await openDb();
  return new Promise((resolve, reject) => {
    const tx = db.transaction(STORE_PAIRING, "readonly");
    const req = tx.objectStore(STORE_PAIRING).get("active");
    req.onsuccess = () => resolve(req.result || null);
    req.onerror = () => reject(req.error);
  });
}

export async function clearPairing() {
  const db = await openDb();
  return new Promise((resolve, reject) => {
    const tx = db.transaction([STORE_PAIRING, STORE_QUEUE], "readwrite");
    tx.objectStore(STORE_PAIRING).delete("active");
    tx.objectStore(STORE_QUEUE).clear();
    tx.oncomplete = () => resolve();
    tx.onerror = () => reject(tx.error);
  });
}

export async function enqueueOfflineText(item) {
  const db = await openDb();
  const existing = await listOfflineQueue();
  const now = Date.now();
  const fresh = existing.filter((x) => now - x.createdTs < QUEUE_TTL_MS).slice(-(MAX_QUEUE_ITEMS - 1));
  fresh.push(item);

  return new Promise((resolve, reject) => {
    const tx = db.transaction(STORE_QUEUE, "readwrite");
    const store = tx.objectStore(STORE_QUEUE);
    store.clear();
    for (const x of fresh) store.put(x);
    tx.oncomplete = () => resolve(fresh.length);
    tx.onerror = () => reject(tx.error);
  });
}

export async function listOfflineQueue() {
  const db = await openDb();
  const now = Date.now();
  return new Promise((resolve, reject) => {
    const tx = db.transaction(STORE_QUEUE, "readonly");
    const req = tx.objectStore(STORE_QUEUE).getAll();
    req.onsuccess = () => {
      const items = (req.result || []).filter((x) => now - x.createdTs < QUEUE_TTL_MS);
      items.sort((a, b) => a.createdTs - b.createdTs);
      resolve(items);
    };
    req.onerror = () => reject(req.error);
  });
}

export async function removeOfflineItem(id) {
  const db = await openDb();
  return new Promise((resolve, reject) => {
    const tx = db.transaction(STORE_QUEUE, "readwrite");
    tx.objectStore(STORE_QUEUE).delete(id);
    tx.oncomplete = () => resolve();
    tx.onerror = () => reject(tx.error);
  });
}
