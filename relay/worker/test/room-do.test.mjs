import test from "node:test";
import assert from "node:assert/strict";
import worker, { RoomDO } from "../src/index.mjs";

class MockStorage {
  constructor() {
    this.map = new Map();
    this.putCounts = new Map();
  }
  async get(k) {
    return this.map.get(k);
  }
  async put(k, v) {
    this.map.set(k, v);
    this.putCounts.set(k, (this.putCounts.get(k) || 0) + 1);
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
    CHUNK_ACK_TIMEOUT_MS: "200",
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

  // 3b. Unauthenticated / wrong-token /api/send and /api/room/status -> 403 UNAUTHORIZED
  const unauthStatus = await room.fetch(new Request(`https://relay.test/api/room/status?roomId=${roomId}`));
  assert.equal(unauthStatus.status, 403);
  assert.equal((await unauthStatus.json()).code, "UNAUTHORIZED");

  const wrongStatus = await room.fetch(
    new Request(`https://relay.test/api/room/status?roomId=${roomId}`, {
      headers: { "X-PC-Auth-Token": wrongToken }
    })
  );
  assert.equal(wrongStatus.status, 403);

  const unauthSend = await room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        v: 1,
        type: "text",
        roomId,
        msgId: "msg-unauth-0001",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  assert.equal(unauthSend.status, 403);
  assert.equal((await unauthSend.json()).code, "UNAUTHORIZED");

  // 4. Send when offline -> 409 DEVICE_OFFLINE
  const offlineRes = await room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": token },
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
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": token },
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
        "X-PC-Auth-Token": token,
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
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": token },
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
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": token },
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

test("RoomDO enforces PWA token on /ws/pwa, forwards file-offer/accept/cancel, and broadcasts peer-offline", async () => {
  const roomId = "AbCdEfGhIjKlMnOpQrStUv";
  const pcToken = "pc_secret_token_0123456789abcdef0123456789a";
  const pwaToken = "pwa_secret_token_9876543210fedcba9876543210";
  const wrongPwaToken = "pwa_wrong__token_9876543210fedcba9876543210";
  const { ctx, room } = makeRoomDO();

  // Register room with both pcAuthToken and pwaAuthToken
  const reg = await room.fetch(
    new Request("https://relay.test/api/room/register", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": pcToken },
      body: JSON.stringify({ roomId, deviceId: "dev-win-0001", name: "Windows", pwaAuthToken: pwaToken })
    })
  );
  assert.equal(reg.status, 201);
  assert.ok(await ctx.storage.get("pwaAuthHash"), "pwaAuthHash must be persisted");
  assert.notEqual(await ctx.storage.get("pwaAuthHash"), pwaToken, "must store hash not raw pwaToken");

  // PWA token cannot revoke room
  const pwaRevoke = await room.fetch(
    new Request("https://relay.test/api/room/revoke", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": pwaToken },
      body: JSON.stringify({ roomId })
    })
  );
  assert.equal(pwaRevoke.status, 403);

  // /ws/pwa rejects missing or wrong Sec-WebSocket-Protocol auth token
  const badPwaWs = await room.fetch(
    new Request(`https://relay.test/ws/pwa?roomId=${roomId}&deviceId=pwa-phone-001`, {
      method: "GET",
      headers: {
        Upgrade: "websocket",
        "Sec-WebSocket-Protocol": `clipdrop.v1, auth.${wrongPwaToken}`
      }
    })
  );
  assert.equal(badPwaWs.status, 403);

  // Simulate desktop + pwa connected sockets
  const wsWin = new MockSocket();
  ctx.acceptWebSocket(wsWin);
  wsWin.serializeAttachment({ roomId, deviceId: "dev-win-0001", name: "Windows", kind: "desktop", status: "online" });

  const wsPwa = new MockSocket();
  ctx.acceptWebSocket(wsPwa);
  wsPwa.serializeAttachment({ roomId, deviceId: "pwa-phone-001", name: "iPhone", kind: "pwa", status: "online" });

  // Verify room status rejects missing/wrong PWA token, allows valid PWA token
  const stUnauth = await room.fetch(new Request(`https://relay.test/api/room/status?roomId=${roomId}`));
  assert.equal(stUnauth.status, 403);
  const stWrongPwa = await room.fetch(
    new Request(`https://relay.test/api/room/status?roomId=${roomId}`, {
      headers: { "X-PWA-Auth-Token": wrongPwaToken }
    })
  );
  assert.equal(stWrongPwa.status, 403);
  const stRes = await room.fetch(
    new Request(`https://relay.test/api/room/status?roomId=${roomId}`, {
      headers: { "X-PWA-Auth-Token": pwaToken }
    })
  );
  assert.equal(stRes.status, 200);
  const stJson = await stRes.json();
  assert.equal(stJson.onlineCount, 2);
  assert.equal(stJson.devices.find((d) => d.deviceId === "pwa-phone-001").kind, "pwa");

  // Forward file-offer from desktop -> pwa
  const offerP = room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": pcToken },
      body: JSON.stringify({
        v: 1,
        type: "file-offer",
        roomId,
        msgId: "offer-msg-0001",
        fileId: "file-offer-0001",
        deviceId: "dev-win-0001",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(wsPwa.sent.length, 1);
  assert.equal(wsWin.sent.length, 0);
  await room.webSocketMessage(wsPwa, JSON.stringify({ v: 1, type: "ack", msgId: "offer-msg-0001", status: "ok" }));
  assert.equal((await (await offerP).json()).delivered, 1);

  // Forward file-accept from pwa -> desktop (using PWA auth token)
  const accP = room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PWA-Auth-Token": pwaToken },
      body: JSON.stringify({
        v: 1,
        type: "file-accept",
        roomId,
        msgId: "accept-msg-0001",
        fileId: "file-offer-0001",
        deviceId: "pwa-phone-001",
        targetDeviceId: "dev-win-0001",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(wsWin.sent.length, 1);
  await room.webSocketMessage(wsWin, JSON.stringify({ v: 1, type: "ack", msgId: "accept-msg-0001", status: "ok" }));
  assert.equal((await (await accP).json()).delivered, 1);

  // When desktop disconnects, remaining peer receives peer-offline control frame
  wsWin.closed = true;
  await room.webSocketClose(wsWin);
  assert.equal(wsPwa.sent.length, 2);
  const offlineMsg = JSON.parse(wsPwa.sent[1]);
  assert.equal(offlineMsg.type, "peer-offline");
  assert.equal(offlineMsg.deviceId, "dev-win-0001");
});

test("RoomDO rejects duplicate in-flight msgId and preserves pendingAcks invariant under interleaved events", async () => {
  const roomId = "PropRoomId1234567890abcd";
  const token = "pc_prop_token_0123456789abcdef0123456789abc";
  const { ctx, room } = makeRoomDO({ ACK_TIMEOUT_MS: "80", TEXT_RATE_PER_MIN: "600", TEXT_BURST: "200" });

  await room.fetch(
    new Request("https://relay.test/api/room/register", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": token },
      body: JSON.stringify({ roomId, deviceId: "dev-prop-001", name: "PC1" })
    })
  );

  const ws1 = new MockSocket();
  const ws2 = new MockSocket();
  ctx.acceptWebSocket(ws1);
  ctx.acceptWebSocket(ws2);
  ws1.serializeAttachment({ roomId, deviceId: "dev-prop-001", name: "PC1", kind: "desktop", status: "online" });
  ws2.serializeAttachment({ roomId, deviceId: "dev-prop-002", name: "PC2", kind: "desktop", status: "online" });

  // 1. Duplicate in-flight msgId must return 409 REPLAY_OR_EXPIRED without clobbering first waiter.
  const firstP = room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": token },
      body: JSON.stringify({
        v: 1,
        type: "text",
        roomId,
        msgId: "dup-inflight-001",
        deviceId: "dev-prop-001",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  await new Promise((r) => setTimeout(r, 10));

  const dupRes = await room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": token },
      body: JSON.stringify({
        v: 1,
        type: "text",
        roomId,
        msgId: "dup-inflight-001",
        deviceId: "dev-prop-001",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  assert.equal(dupRes.status, 409);
  assert.equal((await dupRes.json()).code, "REPLAY_OR_EXPIRED");

  await room.webSocketMessage(ws2, JSON.stringify({ v: 1, type: "ack", msgId: "dup-inflight-001", status: "ok" }));
  const firstRes = await firstP;
  assert.equal(firstRes.status, 200);
  assert.equal((await firstRes.json()).delivered, 1);

  // 2. Interleaved sends with mixed ack / timeout / disconnect must leave pendingAcks empty.
  const inflight = [];
  for (let i = 0; i < 20; i++) {
    const msgId = `prop-msg-${String(i).padStart(4, "0")}`;
    const p = room.fetch(
      new Request("https://relay.test/api/send", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-PC-Auth-Token": token },
        body: JSON.stringify({
          v: 1,
          type: "text",
          roomId,
          msgId,
          deviceId: "dev-prop-001",
          ts: Date.now(),
          iv: "AAAAAAAAAAAAAAAA",
          ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
        })
      })
    );
    inflight.push({ msgId, p });
  }
  await new Promise((r) => setTimeout(r, 10));
  for (let i = 0; i < inflight.length; i++) {
    if (i % 2 === 0) {
      await room.webSocketMessage(ws2, JSON.stringify({ v: 1, type: "ack", msgId: inflight[i].msgId, status: "ok" }));
    }
  }
  const responses = await Promise.all(inflight.map((x) => x.p));
  for (const res of responses) {
    assert.equal(res.status, 200);
  }
  assert.equal(room.pendingAcks.size, 0, "pendingAcks must be completely drained");
  // Verify STORAGE_LAST_ACTIVE write throttling: 21 sends within 1s should write at most 2 times (register + 1 throttled send).
  assert.ok(
    (ctx.storage.putCounts.get("lastActiveTs") || 0) <= 2,
    `expected throttled lastActiveTs writes <= 2, got ${ctx.storage.putCounts.get("lastActiveTs")}`
  );
});

test("RoomDO treats PWA as a first-class peer (PWA-A <-> PWA-B text, file-offer/accept, binary chunk, echo exclusion)", async () => {
  const roomId = "PwaPeerRoom1234567890a";
  const pcToken = "pc_peer_token_0123456789abcdef0123456789";
  const pwaToken = "pwa_peer_token_9876543210fedcba987654321";
  const { ctx, room } = makeRoomDO();

  await room.fetch(
    new Request("https://relay.test/api/room/register", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": pcToken },
      body: JSON.stringify({ roomId, deviceId: "dev-pc-0001", name: "PC", pwaAuthToken: pwaToken })
    })
  );

  const wsPc = new MockSocket();
  const wsPwaA = new MockSocket();
  const wsPwaB = new MockSocket();
  ctx.acceptWebSocket(wsPc);
  ctx.acceptWebSocket(wsPwaA);
  ctx.acceptWebSocket(wsPwaB);
  wsPc.serializeAttachment({ roomId, deviceId: "dev-pc-0001", name: "PC", kind: "desktop", status: "online" });
  wsPwaA.serializeAttachment({ roomId, deviceId: "pwa-phone-A", name: "Phone A", kind: "pwa", status: "online" });
  wsPwaB.serializeAttachment({ roomId, deviceId: "pwa-phone-B", name: "Phone B", kind: "pwa", status: "online" });

  // (c) /api/room/status lists both PC and PWA peers
  const statusRes = await room.fetch(
    new Request(`https://relay.test/api/room/status?roomId=${roomId}`, {
      headers: { "X-PWA-Auth-Token": pwaToken }
    })
  );
  assert.equal(statusRes.status, 200);
  const statusJson = await statusRes.json();
  assert.equal(statusJson.onlineCount, 3);
  assert.deepEqual(
    statusJson.devices.map((d) => d.kind).sort(),
    ["desktop", "pwa", "pwa"]
  );

  // (a) PWA-A -> PWA-B targeted text routing + sender echo exclusion
  const txtP = room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "X-PWA-Auth-Token": pwaToken,
        "X-Sender-Device-Id": "pwa-phone-A"
      },
      body: JSON.stringify({
        v: 1,
        type: "text",
        roomId,
        msgId: "pwa-txt-0001",
        targetDeviceId: "pwa-phone-B",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(wsPwaA.sent.length, 0, "sender PWA-A must not receive echo");
  assert.equal(wsPc.sent.length, 0, "untargeted PC must not receive targeted send");
  assert.equal(wsPwaB.sent.length, 1, "target PWA-B must receive text");
  await room.webSocketMessage(wsPwaB, JSON.stringify({ v: 1, type: "ack", msgId: "pwa-txt-0001", status: "ok" }));
  assert.equal((await (await txtP).json()).delivered, 1);

  // (b) PWA-A -> PWA-B file-offer, file-accept, and binary file-chunk forwarding
  const offerP = room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PWA-Auth-Token": pwaToken },
      body: JSON.stringify({
        v: 1,
        type: "file-offer",
        roomId,
        msgId: "pwa-offer-01",
        fileId: "pwa-file-001",
        deviceId: "pwa-phone-A",
        targetDeviceId: "pwa-phone-B",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(wsPwaB.sent.length, 2);
  await room.webSocketMessage(wsPwaB, JSON.stringify({ v: 1, type: "ack", msgId: "pwa-offer-01", status: "ok" }));
  assert.equal((await (await offerP).json()).delivered, 1);

  const acceptP = room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PWA-Auth-Token": pwaToken },
      body: JSON.stringify({
        v: 1,
        type: "file-accept",
        roomId,
        msgId: "pwa-accept-1",
        fileId: "pwa-file-001",
        deviceId: "pwa-phone-B",
        targetDeviceId: "pwa-phone-A",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(wsPwaA.sent.length, 1);
  await room.webSocketMessage(wsPwaA, JSON.stringify({ v: 1, type: "ack", msgId: "pwa-accept-1", status: "ok" }));
  assert.equal((await (await acceptP).json()).delivered, 1);

  const chunkP = room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: {
        "Content-Type": "application/octet-stream",
        "X-PWA-Auth-Token": pwaToken,
        "X-Envelope-Version": "1",
        "X-Msg-Type": "file-chunk",
        "X-Room-Id": roomId,
        "X-Msg-Id": "pwa-chunk-01",
        "X-File-Id": "pwa-file-001",
        "X-Chunk-Index": "0",
        "X-Total-Chunks": "1",
        "X-Ts": String(Date.now()),
        "X-IV": "AAAAAAAAAAAAAAAA",
        "X-Sender-Device-Id": "pwa-phone-A",
        "X-Target-Device-Id": "pwa-phone-B"
      },
      body: new Uint8Array(32).fill(9)
    })
  );
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(wsPwaB.sent.length, 3);
  assert.ok(wsPwaB.sent[2] instanceof Uint8Array);
  await room.webSocketMessage(wsPwaB, JSON.stringify({ v: 1, type: "ack", msgId: "pwa-chunk-01", status: "ok" }));
  assert.equal((await (await chunkP).json()).delivered, 1);
});

test("RoomDO uses CHUNK_ACK_TIMEOUT_MS for binary file-chunk and ACK_TIMEOUT_MS for text", async () => {
  const roomId = "ChunkTimeoutRoom123456";
  const token = "pc_chunk_token_0123456789abcdef0123456789";
  const { ctx, room } = makeRoomDO({ ACK_TIMEOUT_MS: "50", CHUNK_ACK_TIMEOUT_MS: "250" });

  await room.fetch(
    new Request("https://relay.test/api/room/register", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": token },
      body: JSON.stringify({ roomId, deviceId: "dev-rx-0001", name: "Phone" })
    })
  );
  const ws = new MockSocket();
  ctx.acceptWebSocket(ws);
  ws.serializeAttachment({ roomId, deviceId: "dev-rx-0001", name: "Phone", kind: "pwa", status: "online" });

  // Text envelope times out quickly at ACK_TIMEOUT_MS (50ms)
  const txtRes = await room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": token },
      body: JSON.stringify({
        v: 1,
        type: "text",
        roomId,
        msgId: "txt-short-to-1",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  const txtJson = await txtRes.json();
  assert.equal(txtJson.delivered, 0);
  assert.equal(txtJson.acks[0].status, "timeout");

  // Binary chunk succeeds when ACK arrives after ACK_TIMEOUT_MS (50ms) but before CHUNK_ACK_TIMEOUT_MS (250ms)
  const chunkP = room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: {
        "X-PC-Auth-Token": token,
        "Content-Type": "application/octet-stream",
        "X-Envelope-Version": "1",
        "X-Msg-Type": "file-chunk",
        "X-Room-Id": roomId,
        "X-Msg-Id": "chunk-wide-to-1",
        "X-File-Id": "file-wide-0001",
        "X-Chunk-Index": "0",
        "X-Total-Chunks": "1",
        "X-Ts": String(Date.now()),
        "X-IV": "AAAAAAAAAAAAAAAA"
      },
      body: new Uint8Array(32).fill(3)
    })
  );
  await new Promise((r) => setTimeout(r, 100));
  await room.webSocketMessage(ws, JSON.stringify({ v: 1, type: "ack", msgId: "chunk-wide-to-1", status: "ok" }));
  const chunkJson = await (await chunkP).json();
  assert.equal(chunkJson.delivered, 1);
  assert.equal(chunkJson.acks[0].status, "ok");
});
