/**
 * Pure Web Crypto helpers shared by the PWA and Node.js verification tests.
 * Zero DOM dependencies.
 */

const enc = new TextEncoder();
const dec = new TextDecoder();

export function bytesToBase64Url(bytes) {
  let bin = "";
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

export function base64UrlToBytes(str) {
  const padded = str.replace(/-/g, "+").replace(/_/g, "/") + "=".repeat((4 - (str.length % 4)) % 4);
  const bin = atob(padded);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

export function makeCanonicalAad({ roomId, msgType, msgId, fileId = "-", chunkIndex = 0, ts }) {
  return `v1|${roomId}|${msgType}|${msgId}|${fileId}|${chunkIndex}|${ts}`;
}

export function randomId(byteLen = 16) {
  const buf = new Uint8Array(byteLen);
  globalThis.crypto.getRandomValues(buf);
  return bytesToBase64Url(buf);
}

export function randomIv12() {
  const buf = new Uint8Array(12);
  globalThis.crypto.getRandomValues(buf);
  return buf;
}

/**
 * Imports a raw 256-bit room key as a NON-EXTRACTABLE AES-GCM CryptoKey
 * so XSS cannot trivially export the raw key bytes from IndexedDB.
 */
export async function importRoomKey(keyBase64url, { extractable = false } = {}) {
  const raw = base64UrlToBytes(keyBase64url);
  if (raw.byteLength !== 32) {
    throw new Error(`Expected 32-byte AES-256 key, got ${raw.byteLength}`);
  }
  return globalThis.crypto.subtle.importKey("raw", raw, { name: "AES-GCM" }, extractable, [
    "encrypt",
    "decrypt"
  ]);
}

export async function encryptBytes(cryptoKey, plaintextBytes, aadParams) {
  const iv = randomIv12();
  const aad = makeCanonicalAad(aadParams);
  const ctBuf = await globalThis.crypto.subtle.encrypt(
    { name: "AES-GCM", iv, additionalData: enc.encode(aad), tagLength: 128 },
    cryptoKey,
    plaintextBytes
  );
  return {
    iv,
    ivBase64url: bytesToBase64Url(iv),
    ciphertext: new Uint8Array(ctBuf),
    ciphertextBase64url: bytesToBase64Url(new Uint8Array(ctBuf)),
    aad
  };
}

export async function decryptBytes(cryptoKey, ivBytes, ciphertextBytes, aadParams) {
  const aad = makeCanonicalAad(aadParams);
  const ptBuf = await globalThis.crypto.subtle.decrypt(
    { name: "AES-GCM", iv: ivBytes, additionalData: enc.encode(aad), tagLength: 128 },
    cryptoKey,
    ciphertextBytes
  );
  return new Uint8Array(ptBuf);
}

export async function encryptJson(cryptoKey, obj, aadParams) {
  const plaintext = enc.encode(JSON.stringify(obj));
  return encryptBytes(cryptoKey, plaintext, aadParams);
}

export async function sha256Hex(buffer) {
  const digest = await globalThis.crypto.subtle.digest("SHA-256", buffer);
  return [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

/**
 * Adaptive chunk sizing: 256 KiB for <= 2 MiB files, 512 KiB–1 MiB for larger files
 * to reduce HTTP/DO wakeup overhead and avoid false 429 rate limits on 50 MB uploads.
 */
export function chooseChunkSize(fileSize) {
  if (fileSize <= 2 * 1024 * 1024) return 256 * 1024;
  if (fileSize <= 20 * 1024 * 1024) return 512 * 1024;
  return 1024 * 1024;
}

export function decodeUtf8(bytes) {
  return dec.decode(bytes);
}

export function decodeBinaryWsFrame(arrayBuffer) {
  const bytes = new Uint8Array(arrayBuffer);
  if (bytes.byteLength < 4 + 16) {
    throw new Error("INVALID_ENVELOPE");
  }
  const metaLen = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength).getUint32(0, false);
  if (metaLen === 0 || 4 + metaLen > bytes.byteLength) {
    throw new Error("INVALID_ENVELOPE");
  }
  const meta = JSON.parse(dec.decode(bytes.subarray(4, 4 + metaLen)));
  const ciphertext = bytes.subarray(4 + metaLen);
  return { meta, ciphertext };
}

export const HKDF_INFO_PREFIX = "clipdrop-v2|";
export const SUBKEY_PURPOSES = Object.freeze(["text", "chunk", "lan", "auth"]);

/**
 * RFC 5869 HKDF-SHA256 derivation via Web Crypto API.
 * Note: v1 room key remains active on the wire by default until explicit cutover.
 */
export async function deriveHkdfSha256(ikmBytes, saltBytes, infoStr, byteLength = 32) {
  const baseKey = await globalThis.crypto.subtle.importKey("raw", ikmBytes, "HKDF", false, ["deriveBits"]);
  const bits = await globalThis.crypto.subtle.deriveBits(
    {
      name: "HKDF",
      hash: "SHA-256",
      salt: saltBytes,
      info: enc.encode(infoStr)
    },
    baseKey,
    byteLength * 8
  );
  return new Uint8Array(bits);
}

/**
 * Derives 32-byte domain-separated subkeys ({ text, chunk, lan, auth }) from a v2 master room key.
 */
export async function deriveRoomSubkeys(keyBase64url, roomId) {
  const raw = base64UrlToBytes(keyBase64url);
  if (raw.byteLength !== 32) {
    throw new Error(`Expected 32-byte master key, got ${raw.byteLength}`);
  }
  if (!roomId) {
    throw new Error("Expected non-empty roomId");
  }
  const salt = enc.encode(roomId);
  const out = {};
  for (const purpose of SUBKEY_PURPOSES) {
    out[purpose] = await deriveHkdfSha256(raw, salt, `${HKDF_INFO_PREFIX}${purpose}`, 32);
  }
  return out;
}

export function parsePairingUrl(rawUrl) {
  let u;
  try {
    u = new URL(rawUrl.trim());
  } catch {
    return null;
  }
  const m = u.pathname.match(/\/r\/([A-Za-z0-9_-]{16,64})\/?$/);
  const hash = u.hash.startsWith("#") ? u.hash.slice(1) : "";
  const parts = hash.split(".");
  if (!m || parts.length !== 2) {
    return null;
  }
  const [keyBase64url, pwaAuthToken] = parts;
  if (!/^[A-Za-z0-9_-]{43}$/.test(keyBase64url) || !/^[A-Za-z0-9_-]{16,128}$/.test(pwaAuthToken)) {
    return null;
  }
  return { roomId: m[1], keyBase64url, pwaAuthToken, origin: u.origin };
}
