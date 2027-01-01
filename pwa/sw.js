const CACHE_NAME = "clipdrop-static-v10";
const SHARE_DB_NAME = "clipdrop-share-v1";
const SHARE_STORE_NAME = "pending";
const SHARE_KEY = "latest";
const SHARE_TTL_MS = 10 * 60 * 1000;

const STATIC_ASSETS = [
  "/",
  "/index.html",
  "/styles.css",
  "/app.js",
  "/crypto.js",
  "/sha256.js",
  "/file-sink.js",
  "/peer-utils.js",
  "/share-target.js",
  "/storage.js",
  "/transfer-fsm.js",
  "/transport.js",
  "/ui.js",
  "/manifest.json",
  "/icons/icon.svg",
  "/icons/icon-maskable.svg"
];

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

async function saveSharePayload(payload) {
  const db = await openShareDb();
  return new Promise((resolve, reject) => {
    const tx = db.transaction(SHARE_STORE_NAME, "readwrite");
    tx.objectStore(SHARE_STORE_NAME).put(payload, SHARE_KEY);
    tx.oncomplete = () => {
      db.close();
      resolve();
    };
    tx.onerror = () => {
      db.close();
      reject(tx.error);
    };
  });
}

async function handleShareTargetPost(request) {
  try {
    const formData = await request.formData();
    const title = String(formData.get("title") || "").trim();
    const text = String(formData.get("text") || "").trim();
    const url = String(formData.get("url") || "").trim();
    const rawFiles = formData.getAll("files");
    const files = rawFiles.filter((f) => f && typeof f === "object" && "size" in f && f.size >= 0);

    await saveSharePayload({
      title,
      text,
      url,
      files,
      createdTs: Date.now(),
      expiresAt: Date.now() + SHARE_TTL_MS
    });
  } catch {
    // Still redirect back to app shell safely without sending anything over the network
  }
  return Response.redirect("./?shared=1", 303);
}

self.addEventListener("install", (event) => {
  self.skipWaiting();
  event.waitUntil(caches.open(CACHE_NAME).then((cache) => cache.addAll(STATIC_ASSETS)));
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    caches.keys().then((keys) =>
      Promise.all(keys.filter((k) => k !== CACHE_NAME).map((k) => caches.delete(k)))
    )
  );
  self.clients.claim();
});

self.addEventListener("fetch", (event) => {
  const url = new URL(event.request.url);
  // Intercept Web Share Target POST locally (zero network calls)
  if (
    event.request.method === "POST" &&
    url.origin === self.location.origin &&
    (url.pathname === "/share-target" || url.pathname.endsWith("/share-target"))
  ) {
    event.respondWith(handleShareTargetPost(event.request));
    return;
  }
  // Always bypass cache for API & WebSocket endpoints
  if (url.pathname.startsWith("/api/") || url.pathname.startsWith("/ws/")) {
    return;
  }
  // Network-first for HTML navigation so pairing updates propagate immediately
  if (event.request.mode === "navigate" || url.pathname.startsWith("/r/")) {
    event.respondWith(
      fetch(event.request).catch(() => caches.match(event.request).then((r) => r || caches.match("/index.html")))
    );
    return;
  }
  // Network-first for static assets so PWA protocol upgrades take effect immediately without stale cache
  event.respondWith(
    fetch(event.request)
      .then((res) => {
        if (res.ok && event.request.method === "GET") {
          const copy = res.clone();
          caches
            .open(CACHE_NAME)
            .then((c) => c.put(event.request, copy))
            .catch(() => {});
        }
        return res;
      })
      .catch(() => caches.match(event.request))
  );
});
