import {
  RE_ROOM_ID,
  SECURITY_HEADERS,
  corsHeaders,
  errorResponse,
  jsonResponse,
  parseBinaryChunkHeaders
} from "./protocol.mjs";
import { RoomDO } from "./room-do.mjs";

export { RoomDO };

// Lightweight per-isolate guards (per-IP register limiter + global daily circuit breaker)
const registerBuckets = new Map();
const dailyCounter = {
  day: new Date().toISOString().slice(0, 10),
  requests: 0,
  bytes: 0
};

function checkCircuitBreaker(env, byteLen) {
  const today = new Date().toISOString().slice(0, 10);
  if (dailyCounter.day !== today) {
    dailyCounter.day = today;
    dailyCounter.requests = 0;
    dailyCounter.bytes = 0;
  }
  const maxReq = Number(env.DAILY_REQUEST_LIMIT || 50000);
  const maxBytes = Number(env.DAILY_BYTES_LIMIT || 536870912);
  if (dailyCounter.requests + 1 > maxReq || dailyCounter.bytes + byteLen > maxBytes) {
    return false;
  }
  dailyCounter.requests += 1;
  dailyCounter.bytes += byteLen;
  return true;
}

const MAX_REGISTER_BUCKETS = 1000;
const HARD_CAP_REGISTER_BUCKETS = 2000;

function pruneRegisterBuckets(now, windowMs) {
  for (const [key, timestamps] of registerBuckets.entries()) {
    const active = timestamps.filter((t) => now - t < windowMs);
    if (active.length === 0) {
      registerBuckets.delete(key);
    } else if (active.length !== timestamps.length) {
      registerBuckets.set(key, active);
    }
  }
  if (registerBuckets.size > HARD_CAP_REGISTER_BUCKETS) {
    const overflow = registerBuckets.size - HARD_CAP_REGISTER_BUCKETS;
    let removed = 0;
    for (const key of registerBuckets.keys()) {
      registerBuckets.delete(key);
      if (++removed >= overflow) break;
    }
  }
}

function checkRegisterIpLimit(env, ip) {
  const now = Date.now();
  const limit = Number(env.REGISTER_PER_IP_PER_HOUR || 10);
  const windowMs = 3600_000;
  if (registerBuckets.size > MAX_REGISTER_BUCKETS) {
    pruneRegisterBuckets(now, windowMs);
  }
  const arr = (registerBuckets.get(ip) || []).filter((t) => now - t < windowMs);
  if (arr.length >= limit) {
    return false;
  }
  arr.push(now);
  registerBuckets.set(ip, arr);
  return true;
}

async function verifyTurnstileIfConfigured(env, token, ip) {
  const secret = env.TURNSTILE_SECRET;
  if (!secret) return true;
  if (!token) return false;
  try {
    const form = new URLSearchParams({ secret, response: token, remoteip: ip });
    const res = await fetch("https://challenges.cloudflare.com/turnstile/v0/siteverify", {
      method: "POST",
      body: form
    });
    const out = await res.json();
    return Boolean(out.success);
  } catch {
    return false;
  }
}

export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    const cors = corsHeaders(request, env || {});

    if (request.method === "OPTIONS") {
      return new Response(null, { status: 204, headers: cors });
    }

    if (url.pathname === "/api/health") {
      return jsonResponse({ ok: true, version: "1.2-draft", ts: Date.now() }, 200, cors);
    }

    const contentLen = Number(request.headers.get("Content-Length") || 0);
    if (url.pathname.startsWith("/api/") && !checkCircuitBreaker(env, contentLen)) {
      return errorResponse("RATE_LIMITED", 429, "Daily relay circuit breaker triggered", {
        ...cors,
        "Retry-After": "3600"
      });
    }

    if (request.method === "POST" && url.pathname === "/api/room/register") {
      const ip = request.headers.get("CF-Connecting-IP") || "local";
      if (!checkRegisterIpLimit(env, ip)) {
        return errorResponse("RATE_LIMITED", 429, "Too many room registrations from this IP", {
          ...cors,
          "Retry-After": "600"
        });
      }
      if (env.INVITE_SECRET && request.headers.get("X-Invite-Secret") !== env.INVITE_SECRET) {
        return errorResponse("UNAUTHORIZED", 403, "Invalid invite secret", cors);
      }
      const turnstileToken = request.headers.get("X-Turnstile-Token") || "";
      if (!(await verifyTurnstileIfConfigured(env, turnstileToken, ip))) {
        return errorResponse("UNAUTHORIZED", 403, "Turnstile verification failed", cors);
      }

      const cloned = request.clone();
      let body;
      try {
        body = await cloned.json();
      } catch {
        return errorResponse("INVALID_ENVELOPE", 400, "Invalid JSON body", cors);
      }
      if (!RE_ROOM_ID.test(body?.roomId || "")) {
        return errorResponse("INVALID_ENVELOPE", 400, "Invalid roomId", cors);
      }
      const stub = env.ROOM_DO.get(env.ROOM_DO.idFromName(body.roomId));
      const res = await stub.fetch(request);
      return withCors(res, cors);
    }

    if (request.method === "POST" && url.pathname === "/api/room/revoke") {
      const cloned = request.clone();
      let body;
      try {
        body = await cloned.json();
      } catch {
        return errorResponse("INVALID_ENVELOPE", 400, "Invalid JSON body", cors);
      }
      if (!RE_ROOM_ID.test(body?.roomId || "")) {
        return errorResponse("INVALID_ENVELOPE", 400, "Invalid roomId", cors);
      }
      const stub = env.ROOM_DO.get(env.ROOM_DO.idFromName(body.roomId));
      const res = await stub.fetch(request);
      return withCors(res, cors);
    }

    if (request.method === "GET" && (url.pathname === "/ws/pc" || url.pathname === "/ws/pwa")) {
      const roomId = url.searchParams.get("roomId") || "";
      if (!RE_ROOM_ID.test(roomId)) {
        return errorResponse("INVALID_ENVELOPE", 400, "Invalid roomId", cors);
      }
      const stub = env.ROOM_DO.get(env.ROOM_DO.idFromName(roomId));
      return stub.fetch(request);
    }

    if (request.method === "POST" && url.pathname === "/api/send") {
      const contentType = (request.headers.get("Content-Type") || "").toLowerCase();
      let roomId = "";
      if (contentType.includes("application/octet-stream")) {
        const parsed = parseBinaryChunkHeaders(request.headers);
        if (parsed.error) return errorResponse("INVALID_ENVELOPE", 400, parsed.error, cors);
        roomId = parsed.meta.roomId;
      } else {
        const cloned = request.clone();
        let envBody;
        try {
          envBody = await cloned.json();
        } catch {
          return errorResponse("INVALID_ENVELOPE", 400, "Invalid JSON payload", cors);
        }
        roomId = envBody?.roomId || "";
        if (!RE_ROOM_ID.test(roomId)) {
          return errorResponse("INVALID_ENVELOPE", 400, "Invalid roomId", cors);
        }
      }
      const stub = env.ROOM_DO.get(env.ROOM_DO.idFromName(roomId));
      const res = await stub.fetch(request);
      return withCors(res, cors);
    }

    if (request.method === "GET" && url.pathname === "/api/room/status") {
      const roomId = url.searchParams.get("roomId") || "";
      if (!RE_ROOM_ID.test(roomId)) {
        return errorResponse("INVALID_ENVELOPE", 400, "Invalid roomId", cors);
      }
      const stub = env.ROOM_DO.get(env.ROOM_DO.idFromName(roomId));
      const res = await stub.fetch(request);
      return withCors(res, cors);
    }

    // Static PWA routing via Workers Assets binding with strict security headers
    if (env.ASSETS) {
      let assetUrl = new URL(request.url);
      if (url.pathname.startsWith("/r/")) {
        // Request "/" instead of "/index.html" to avoid Cloudflare Assets 307 redirect stripping /r/<roomId>
        assetUrl.pathname = "/";
      }
      const assetRes = await env.ASSETS.fetch(new Request(assetUrl.toString(), request));
      const headers = new Headers(assetRes.headers);
      for (const [k, v] of Object.entries(SECURITY_HEADERS)) {
        headers.set(k, v);
      }
      if (url.pathname === "/sw.js") {
        headers.set("Cache-Control", "no-store");
      }
      return new Response(assetRes.body, {
        status: assetRes.status,
        statusText: assetRes.statusText,
        headers
      });
    }

    return errorResponse("ROOM_NOT_FOUND", 404, "Not found", cors);
  }
};

function withCors(res, cors) {
  const headers = new Headers(res.headers);
  for (const [k, v] of Object.entries(cors)) headers.set(k, v);
  headers.set("Referrer-Policy", "no-referrer");
  headers.set("X-Content-Type-Options", "nosniff");
  return new Response(res.body, { status: res.status, headers });
}
