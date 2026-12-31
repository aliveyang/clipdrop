import test from "node:test";
import assert from "node:assert/strict";
import worker, { RoomDO } from "../src/index.mjs";

class MockStorage {
  constructor() {
    this.map = new Map();
  }
  async get(k) {
    return this.map.get(k);
  }
  async put(k, v) {
    this.map.set(k, v);
  }
}

class MockSocket {
  constructor() {
    this.attachment = null;
    this.sent = [];
    this.closed = false;
  }
  serializeAttachment(v) {
    this.attachment = structuredClone(v);
  }
  deserializeAttachment() {
    return this.attachment;
  }
  send(data) {
    if (this.closed) throw new Error("socket closed");
    this.sent.push(data);
  }
  close() {
    this.closed = true;
  }
}

class MockCtx {
  constructor() {
    this.storage = new MockStorage();
    this.sockets = [];
  }
  acceptWebSocket(ws) {
    this.sockets.push(ws);
  }
  getWebSockets() {
    return this.sockets.filter((s) => !s.closed);
  }
}

function makeRoomDO(envOverrides = {}) {
  const ctx = new MockCtx();
  const env = {
    MAX_DEVICES_PER_ROOM: "10",
    ACK_TIMEOUT_MS: "200",
    TEXT_RATE_PER_MIN: "30",
    TEXT_BURST: "15",
    CHUNK_RATE_PER_MIN: "120",
    CHUNK_BURST: "30",
    ...envOverrides
  };
  return { ctx, room: new RoomDO(ctx, env) };
}

test("RoomDO registers room, rejects wrong token with 403, forwards text + binary chunk, times out ACK, and revokes", async () => {
  const roomId = "AbCdEfGhIjKlMnOpQrStUv";
  const token = "pc_secret_token_0123456789abcdef0123456789a";
  const wrongToken = "pc_wrong__token_0123456789abcdef0123456789a";
  const { ctx, room } = makeRoomDO();

  // 1. Register room
  const regRes = await room.fetch(
    new Request("https://relay.test/api/room/register", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": token },
      body: JSON.stringify({ roomId, deviceId: "device-win-001", name: "ALIVEYANG" })
    })
  );
  assert.equal(regRes.status, 201);
  const regJson = await regRes.json();
  assert.equal(regJson.ok, true);
  assert.ok(await ctx.storage.get("authHash"), "authHash must be stored");
  assert.notEqual(await ctx.storage.get("authHash"), token, "must store SHA-256 hash, not raw token");

  // 2. Reject re-register with wrong token
  const badRegRes = await room.fetch(
    new Request("https://relay.test/api/room/register", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": wrongToken },
      body: JSON.stringify({ roomId, deviceId: "device-evil-999" })
    })
  );
  assert.equal(badRegRes.status, 403);
  assert.equal((await badRegRes.json()).code, "UNAUTHORIZED");

  // 3. Reject /ws/pc upgrade with wrong token (without touching WebSocketPair)
  const badWsRes = await room.fetch(
    new Request(`https://relay.test/ws/pc?roomId=${roomId}&deviceId=device-evil-999`, {
      method: "GET",
      headers: { Upgrade: "websocket", "X-PC-Auth-Token": wrongToken }
    })
  );
  assert.equal(badWsRes.status, 403);

  // 4. Send when offline -> 409 DEVICE_OFFLINE
  const offlineRes = await room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        v: 1,
        type: "text",
        roomId,
        msgId: "msg-offline-001",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  assert.equal(offlineRes.status, 409);

  // 5. Simulate hibernation-restored socket via ctx.acceptWebSocket + serializeAttachment
  const ws = new MockSocket();
  ctx.acceptWebSocket(ws);
  ws.serializeAttachment({ roomId, deviceId: "device-win-001", name: "ALIVEYANG", status: "online" });

  // 6. Send text -> delivered with immediate ACK
  const sendPromise = room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        v: 1,
        type: "text",
        roomId,
        msgId: "msg-text-0001",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(ws.sent.length, 1);
  await room.webSocketMessage(ws, JSON.stringify({ v: 1, type: "ack", msgId: "msg-text-0001", status: "ok" }));
  const sendRes = await sendPromise;
  assert.equal(sendRes.status, 200);
  const sendJson = await sendRes.json();
  assert.equal(sendJson.delivered, 1);

  // 7. Send binary chunk without sending ACK -> ACK timeout triggers cleanly
  const chunkPayload = new Uint8Array(32).fill(7);
  const chunkRes = await room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: {
        "Content-Type": "application/octet-stream",
        "X-Envelope-Version": "1",
        "X-Msg-Type": "file-chunk",
        "X-Room-Id": roomId,
        "X-Msg-Id": "chunk-msg-0001",
        "X-File-Id": "file-demo-0001",
        "X-Chunk-Index": "0",
        "X-Total-Chunks": "1",
        "X-Ts": String(Date.now()),
        "X-IV": "AAAAAAAAAAAAAAAA"
      },
      body: chunkPayload
    })
  );
  assert.equal(chunkRes.status, 200);
  const chunkJson = await chunkRes.json();
  assert.equal(chunkJson.delivered, 0);
  assert.equal(chunkJson.acks[0].status, "timeout");
  assert.ok(ws.sent[1] instanceof Uint8Array, "binary chunk forwarded as Uint8Array frame");

  // 8. Revoke with wrong token -> 403; correct token -> 200 and closes sockets
  const badRevoke = await room.fetch(
    new Request("https://relay.test/api/room/revoke", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": wrongToken },
      body: JSON.stringify({ roomId })
    })
  );
  assert.equal(badRevoke.status, 403);

  const okRevoke = await room.fetch(
    new Request("https://relay.test/api/room/revoke", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": token },
      body: JSON.stringify({ roomId })
    })
  );
  assert.equal(okRevoke.status, 200);
  assert.equal(ws.closed, true);

  // 9. Subsequent send returns 404 ROOM_NOT_FOUND
  const afterRevoke = await room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        v: 1,
        type: "text",
        roomId,
        msgId: "msg-after-revoke",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  assert.equal(afterRevoke.status, 404);
});

test("Worker router serves /api/health with no-referrer header and enforces CORS allowlist", async () => {
  const res = await worker.fetch(
    new Request("https://relay.test/api/health", { headers: { Origin: "https://evil.example" } }),
    {}
  );
  assert.equal(res.status, 200);
  assert.equal(res.headers.get("Referrer-Policy"), "no-referrer");
  assert.equal(res.headers.get("Access-Control-Allow-Origin"), null);
  const json = await res.json();
  assert.equal(json.ok, true);

  const sameOriginRes = await worker.fetch(
    new Request("https://relay.test/api/health", { headers: { Origin: "https://relay.test" } }),
    {}
  );
  assert.equal(sameOriginRes.headers.get("Access-Control-Allow-Origin"), "https://relay.test");
});

test("RoomDO excludes senderDeviceId to prevent loopback and supports targetDeviceId", async () => {
  const roomId = "AbCdEfGhIjKlMnOpQrStUv";
  const token = "pc_secret_token_0123456789abcdef0123456789a";
  const { ctx, room } = makeRoomDO();

  await room.fetch(
    new Request("https://relay.test/api/room/register", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": token },
      body: JSON.stringify({ roomId, deviceId: "dev-win-0001", name: "Windows" })
    })
  );

  const wsWin = new MockSocket();
  ctx.acceptWebSocket(wsWin);
  wsWin.serializeAttachment({ roomId, deviceId: "dev-win-0001", name: "Windows", status: "online" });

  const wsLinux = new MockSocket();
  ctx.acceptWebSocket(wsLinux);
  wsLinux.serializeAttachment({ roomId, deviceId: "dev-linux-01", name: "Ubuntu", status: "online" });

  // PC Windows sends text with deviceId=dev-win-0001 -> only Ubuntu receives it
  const p = room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        v: 1,
        type: "text",
        roomId,
        msgId: "msg-pc-to-pc-1",
        deviceId: "dev-win-0001",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(wsWin.sent.length, 0, "sender desktop must not receive loopback");
  assert.equal(wsLinux.sent.length, 1, "peer desktop must receive forwarded frame");
  await room.webSocketMessage(wsLinux, JSON.stringify({ v: 1, type: "ack", msgId: "msg-pc-to-pc-1", status: "ok" }));
  const res = await p;
  assert.equal(res.status, 200);
  const out = await res.json();
  assert.equal(out.delivered, 1);
  assert.equal(out.totalTargets, 1);

  // Targeted send to offline deviceId returns 409
  const miss = await room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        v: 1,
        type: "text",
        roomId,
        msgId: "msg-pc-to-pc-2",
        deviceId: "dev-win-0001",
        targetDeviceId: "dev-nonexist",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  assert.equal(miss.status, 409);
});
