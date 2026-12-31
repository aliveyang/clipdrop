export const RE_ROOM_ID = /^[A-Za-z0-9_-]{16,64}$/;
export const RE_MSG_ID = /^[A-Za-z0-9_-]{8,64}$/;
export const RE_FILE_ID = /^[A-Za-z0-9_-]{8,64}$/;
export const RE_DEVICE_ID = /^[A-Za-z0-9_-]{8,64}$/;
export const RE_IV_B64URL = /^[A-Za-z0-9_-]{16}$/;
export const RE_CT_B64URL = /^[A-Za-z0-9_-]{22,}$/;
export const RE_NON_NEG_INT = /^[0-9]+$/;
export const RE_POS_INT = /^[1-9][0-9]*$/;

export const SECURITY_HEADERS = {
  "Referrer-Policy": "no-referrer",
  "X-Content-Type-Options": "nosniff",
  "X-Frame-Options": "DENY",
  "Permissions-Policy": "camera=(), microphone=(), geolocation=()",
  "Content-Security-Policy":
    "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; connect-src 'self' https: wss:; manifest-src 'self'; worker-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none';"
};

export function corsHeaders(request, env = {}) {
  const origin = request.headers.get("Origin");
  const headers = {
    "Access-Control-Allow-Methods": "GET, POST, OPTIONS",
    "Access-Control-Allow-Headers":
      "Content-Type, X-PC-Auth-Token, X-PWA-Auth-Token, X-Invite-Secret, X-Turnstile-Token, X-Envelope-Version, X-Msg-Type, X-Room-Id, X-Msg-Id, X-File-Id, X-Chunk-Index, X-Total-Chunks, X-Ts, X-IV, X-Device-Id, X-Sender-Device-Id, X-Target-Device-Id",
    "Access-Control-Max-Age": "86400",
    "Vary": "Origin"
  };
  if (origin) {
    const reqOrigin = new URL(request.url).origin;
    const allowedList = String(env.ALLOWED_ORIGINS || "")
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
    const isLocalhost = /^https?:\/\/(127\.0\.0\.1|localhost)(:\d+)?$/.test(origin);
    if (
      origin === reqOrigin ||
      isLocalhost ||
      allowedList.includes("*") ||
      allowedList.includes(origin)
    ) {
      headers["Access-Control-Allow-Origin"] = origin;
    }
  }
  return headers;
}

export function jsonResponse(body, status = 200, extraHeaders = {}) {
  return new Response(JSON.stringify(body), {
    status,
    headers: {
      "Content-Type": "application/json; charset=utf-8",
      "Cache-Control": "no-store",
      "Referrer-Policy": "no-referrer",
      "X-Content-Type-Options": "nosniff",
      ...extraHeaders
    }
  });
}

export function errorResponse(code, status, message, extraHeaders = {}) {
  return jsonResponse({ ok: false, code, error: message }, status, extraHeaders);
}

export async function sha256Hex(input) {
  const data = typeof input === "string" ? new TextEncoder().encode(input) : input;
  const digest = await crypto.subtle.digest("SHA-256", data);
  return [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

/**
 * Constant-time string comparison to avoid timing side-channels on token hash checks.
 */
export function constantTimeEqual(a, b) {
  if (typeof a !== "string" || typeof b !== "string") return false;
  const enc = new TextEncoder();
  const bufA = enc.encode(a);
  const bufB = enc.encode(b);
  const len = Math.max(bufA.length, bufB.length);
  let diff = bufA.length ^ bufB.length;
  for (let i = 0; i < len; i++) {
    diff |= (bufA[i] ?? 0) ^ (bufB[i] ?? 0);
  }
  return diff === 0;
}

export function validateJsonEnvelope(env) {
  if (!env || typeof env !== "object") return "Envelope must be a JSON object";
  if (env.v !== 1) return "Unsupported envelope version";
  if (
    ![
      "text",
      "file-offer",
      "file-accept",
      "file-cancel",
      "file-meta",
      "file-chunk",
      "ping",
      "pong",
      "ack",
      "status",
      "peer-offline"
    ].includes(env.type)
  ) {
    return "Invalid envelope type";
  }
  if (!RE_ROOM_ID.test(env.roomId || "")) return "Invalid roomId";
  if (!RE_MSG_ID.test(env.msgId || "")) return "Invalid msgId";
  if (!Number.isInteger(env.ts) || env.ts < 0) return "Invalid ts";

  if (["text", "file-offer", "file-accept", "file-cancel", "file-meta", "file-chunk"].includes(env.type)) {
    if (!RE_IV_B64URL.test(env.iv || "")) return "Invalid iv";
    if (!RE_CT_B64URL.test(env.ciphertext || "")) return "Invalid ciphertext";
  }
  if (["file-offer", "file-accept", "file-cancel", "file-meta", "file-chunk"].includes(env.type)) {
    if (!RE_FILE_ID.test(env.fileId || "")) return "Invalid fileId";
  }
  if (env.type === "file-chunk") {
    if (!Number.isInteger(env.chunkIndex) || env.chunkIndex < 0) return "Invalid chunkIndex";
    if (!Number.isInteger(env.totalChunks) || env.totalChunks < 1) return "Invalid totalChunks";
    if (env.chunkIndex >= env.totalChunks) return "chunkIndex out of bounds";
  }
  if (env.deviceId !== undefined && !RE_DEVICE_ID.test(env.deviceId || "")) {
    return "Invalid deviceId";
  }
  if (env.targetDeviceId !== undefined && !RE_DEVICE_ID.test(env.targetDeviceId || "")) {
    return "Invalid targetDeviceId";
  }
  return null;
}

export function parseBinaryChunkHeaders(headers) {
  const version = headers.get("X-Envelope-Version") || "";
  const msgType = headers.get("X-Msg-Type") || "";
  const roomId = headers.get("X-Room-Id") || "";
  const msgId = headers.get("X-Msg-Id") || "";
  const fileId = headers.get("X-File-Id") || "";
  const chunkIndexStr = headers.get("X-Chunk-Index") || "";
  const totalChunksStr = headers.get("X-Total-Chunks") || "";
  const tsStr = headers.get("X-Ts") || "";
  const iv = headers.get("X-IV") || "";
  const deviceId = headers.get("X-Device-Id") || "";
  const targetDeviceId = headers.get("X-Target-Device-Id") || "";

  if (version !== "1") return { error: "X-Envelope-Version must be 1" };
  if (msgType !== "file-chunk") return { error: "X-Msg-Type must be file-chunk" };
  if (!RE_ROOM_ID.test(roomId)) return { error: "Invalid X-Room-Id" };
  if (!RE_MSG_ID.test(msgId)) return { error: "Invalid X-Msg-Id" };
  if (!RE_FILE_ID.test(fileId)) return { error: "Invalid X-File-Id" };
  if (!RE_NON_NEG_INT.test(chunkIndexStr)) return { error: "Invalid X-Chunk-Index" };
  if (!RE_POS_INT.test(totalChunksStr)) return { error: "Invalid X-Total-Chunks" };
  if (!RE_NON_NEG_INT.test(tsStr)) return { error: "Invalid X-Ts" };
  if (!RE_IV_B64URL.test(iv)) return { error: "Invalid X-IV" };
  if (deviceId && !RE_DEVICE_ID.test(deviceId)) return { error: "Invalid X-Device-Id" };
  if (targetDeviceId && !RE_DEVICE_ID.test(targetDeviceId)) return { error: "Invalid X-Target-Device-Id" };

  const chunkIndex = Number(chunkIndexStr);
  const totalChunks = Number(totalChunksStr);
  const ts = Number(tsStr);
  if (chunkIndex >= totalChunks) return { error: "X-Chunk-Index out of bounds" };

  const meta = {
    v: 1,
    type: "file-chunk",
    roomId,
    msgId,
    fileId,
    chunkIndex,
    totalChunks,
    ts,
    iv
  };
  if (deviceId) meta.deviceId = deviceId;
  if (targetDeviceId) meta.targetDeviceId = targetDeviceId;
  return { meta };
}
