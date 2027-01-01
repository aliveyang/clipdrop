import assert from "node:assert/strict";
import crypto from "node:crypto";
import { RoomDO } from "../relay/worker/src/index.mjs";
import {
  bytesToBase64Url,
  decryptBytes,
  decodeBinaryWsFrame,
  decodeUtf8,
  deriveRoomSubkeys,
  encryptBytes,
  encryptJson,
  importRoomKey,
  sha256Hex
} from "../pwa/crypto.js";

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

function makeRoomDO() {
  const ctx = new MockCtx();
  const env = {
    MAX_DEVICES_PER_ROOM: "10",
    ACK_TIMEOUT_MS: "500",
    TEXT_RATE_PER_MIN: "60",
    TEXT_BURST: "30",
    CHUNK_RATE_PER_MIN: "120",
    CHUNK_BURST: "60"
  };
  return { ctx, room: new RoomDO(ctx, env) };
}

async function run() {
  const roomId = "SmokeRoomId1234567890A";
  const pcToken = "pc_smoke_token_0123456789abcdef0123456789";
  const pwaToken = "pwa_smoke_token_9876543210fedcba98765432";
  const rawRoomKey = crypto.randomBytes(32);
  const keyB64 = bytesToBase64Url(rawRoomKey);
  const roomKey = await importRoomKey(keyB64);

  // Verify v2 HKDF subkey derivation works alongside active v1 key
  const subkeys = await deriveRoomSubkeys(keyB64, roomId);
  assert.equal(subkeys.text.byteLength, 32);
  assert.equal(subkeys.chunk.byteLength, 32);
  assert.notEqual(
    Buffer.from(subkeys.text).toString("hex"),
    Buffer.from(subkeys.chunk).toString("hex")
  );

  const { ctx, room } = makeRoomDO();
  const regRes = await room.fetch(
    new Request("https://relay.test/api/room/register", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PC-Auth-Token": pcToken },
      body: JSON.stringify({ roomId, deviceId: "dev-lenovo-01", name: "Lenovo-Ubuntu", pwaAuthToken: pwaToken })
    })
  );
  assert.equal(regRes.status, 201);

  // 1. Unauthorized requests must be rejected with 403 UNAUTHORIZED
  const unauthStatus = await room.fetch(new Request(`https://relay.test/api/room/status?roomId=${roomId}`));
  assert.equal(unauthStatus.status, 403);
  assert.equal((await unauthStatus.json()).code, "UNAUTHORIZED");

  const unauthSend = await room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        v: 1,
        type: "text",
        roomId,
        msgId: "smoke-unauth-001",
        ts: Date.now(),
        iv: "AAAAAAAAAAAAAAAA",
        ciphertext: "BBBBBBBBBBBBBBBBBBBBBBBB"
      })
    })
  );
  assert.equal(unauthSend.status, 403);
  assert.equal((await unauthSend.json()).code, "UNAUTHORIZED");

  // Connect desktop WS (initially locked, then unlocked)
  const wsPc = new MockSocket();
  ctx.acceptWebSocket(wsPc);
  wsPc.serializeAttachment({ roomId, deviceId: "dev-lenovo-01", name: "Lenovo-Ubuntu", kind: "desktop", status: "locked" });

  // 2. Authenticated E2EE text send round-trip
  const textMsgId = "smoke-text-0001";
  const textTs = Date.now();
  const encText = await encryptJson(
    roomKey,
    { text: "hello smoke 测试", format: "plain", createdTs: textTs },
    { roomId, msgType: "text", msgId: textMsgId, ts: textTs }
  );
  const textPromise = room.fetch(
    new Request("https://relay.test/api/send", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-PWA-Auth-Token": pwaToken },
      body: JSON.stringify({
        v: 1,
        type: "text",
        roomId,
        msgId: textMsgId,
        deviceId: "pwa-phone-01",
        ts: textTs,
        iv: encText.ivBase64url,
        ciphertext: encText.ciphertextBase64url
      })
    })
  );
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(wsPc.sent.length, 1);
  const deliveredTextEnv = JSON.parse(wsPc.sent[0]);
  const ptTextBytes = await decryptBytes(
    roomKey,
    Buffer.from(deliveredTextEnv.iv, "base64url"),
    Buffer.from(deliveredTextEnv.ciphertext, "base64url"),
    { roomId, msgType: "text", msgId: deliveredTextEnv.msgId, ts: deliveredTextEnv.ts }
  );
  const ptText = JSON.parse(decodeUtf8(ptTextBytes));
  assert.equal(ptText.text, "hello smoke 测试");
  await room.webSocketMessage(wsPc, JSON.stringify({ v: 1, type: "ack", msgId: textMsgId, status: "ok" }));
  const textRes = await textPromise;
  assert.equal(textRes.status, 200);
  assert.equal((await textRes.json()).delivered, 1);

  // 3. Out-of-order encrypted binary chunks through RoomDO + SHA-256 verification
  const fileId = "smoke-file-0001";
  const original = crypto.randomBytes(1024 * 3 + 17);
  const expectedSha = await sha256Hex(original);
  const chunkSize = 1024;
  const totalChunks = Math.ceil(original.length / chunkSize);
  const sendOrder = [2, 0, 3, 1];
  const reassembled = new Uint8Array(original.length);

  for (const idx of sendOrder) {
    const start = idx * chunkSize;
    const slice = original.subarray(start, Math.min(original.length, start + chunkSize));
    const msgId = `smoke-chunk-00${idx}`;
    const ts = Date.now();
    const encChunk = await encryptBytes(roomKey, slice, {
      roomId,
      msgType: "file-chunk",
      msgId,
      fileId,
      chunkIndex: idx,
      ts
    });
    const sendIdxBefore = wsPc.sent.length;
    const chunkPromise = room.fetch(
      new Request("https://relay.test/api/send", {
        method: "POST",
        headers: {
          "X-PWA-Auth-Token": pwaToken,
          "Content-Type": "application/octet-stream",
          "X-Envelope-Version": "1",
          "X-Msg-Type": "file-chunk",
          "X-Room-Id": roomId,
          "X-Msg-Id": msgId,
          "X-File-Id": fileId,
          "X-Chunk-Index": String(idx),
          "X-Total-Chunks": String(totalChunks),
          "X-Ts": String(ts),
          "X-IV": encChunk.ivBase64url
        },
        body: encChunk.ciphertext
      })
    );
    await new Promise((r) => setTimeout(r, 10));
    const frame = wsPc.sent[sendIdxBefore];
    assert.ok(frame instanceof Uint8Array);
    const { meta, ciphertext } = decodeBinaryWsFrame(frame.buffer.slice(frame.byteOffset, frame.byteOffset + frame.byteLength));
    const plainChunk = await decryptBytes(
      roomKey,
      Buffer.from(meta.iv, "base64url"),
      ciphertext,
      { roomId, msgType: "file-chunk", msgId: meta.msgId, fileId: meta.fileId, chunkIndex: meta.chunkIndex, ts: meta.ts }
    );
    reassembled.set(plainChunk, meta.chunkIndex * chunkSize);
    await room.webSocketMessage(wsPc, JSON.stringify({ v: 1, type: "ack", msgId, status: "ok" }));
    const chunkRes = await chunkPromise;
    assert.equal(chunkRes.status, 200);
    assert.equal((await chunkRes.json()).delivered, 1);
  }
  assert.equal(await sha256Hex(reassembled), expectedSha);

  // 4. Status transition locked -> online visible on /api/room/status
  await room.webSocketMessage(wsPc, JSON.stringify({ v: 1, type: "status", status: "online" }));
  const statusRes = await room.fetch(
    new Request(`https://relay.test/api/room/status?roomId=${roomId}`, {
      headers: { "X-PWA-Auth-Token": pwaToken }
    })
  );
  assert.equal(statusRes.status, 200);
  const statusJson = await statusRes.json();
  assert.equal(statusJson.devices[0].status, "online");

  // 5. peer-offline control frame has unique msgId
  const wsPwa = new MockSocket();
  ctx.acceptWebSocket(wsPwa);
  wsPwa.serializeAttachment({ roomId, deviceId: "pwa-phone-01", name: "Phone", kind: "pwa", status: "online" });
  wsPc.closed = true;
  await room.webSocketClose(wsPc);
  const offlineMsg = JSON.parse(wsPwa.sent[0]);
  assert.equal(offlineMsg.type, "peer-offline");
  assert.match(offlineMsg.msgId, /^offline-\d+-[a-z0-9]+$/);

  console.log("E2E_SMOKE_PASS: 403 auth, text E2EE, out-of-order chunks+SHA256, locked->online status, peer-offline");
}

run().catch((err) => {
  console.error("E2E_SMOKE_FAIL:", err);
  process.exit(1);
});
