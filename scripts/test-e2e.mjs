import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { spawn } from "node:child_process";
import { fileURLToPath } from "node:url";

import {
  encryptBytes,
  encryptJson,
  importRoomKey,
  randomId,
  sha256Hex
} from "../pwa/crypto.js";
import { constantTimeEqual, parseBinaryChunkHeaders, sha256Hex as relaySha256 } from "../relay/worker/src/protocol.mjs";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(__dirname, "..");
const binPath = path.join(repoRoot, "dist", "clipdrop-windows-amd64.exe");

const WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11";

function encodeWsFrame(opcode, payloadBuf) {
  const len = payloadBuf.length;
  let hdr;
  if (len < 126) {
    hdr = Buffer.from([0x80 | opcode, len]);
  } else if (len <= 0xffff) {
    hdr = Buffer.alloc(4);
    hdr[0] = 0x80 | opcode;
    hdr[1] = 126;
    hdr.writeUInt16BE(len, 2);
  } else {
    hdr = Buffer.alloc(10);
    hdr[0] = 0x80 | opcode;
    hdr[1] = 127;
    hdr.writeBigUInt64BE(BigInt(len), 2);
  }
  return Buffer.concat([hdr, payloadBuf]);
}

function attachWsParser(socket, onText) {
  let buf = Buffer.alloc(0);
  socket.on("data", (chunk) => {
    buf = Buffer.concat([buf, chunk]);
    while (buf.length >= 2) {
      const op = buf[0] & 0x0f;
      const masked = (buf[1] & 0x80) !== 0;
      let len = buf[1] & 0x7f;
      let offset = 2;
      if (len === 126) {
        if (buf.length < 4) return;
        len = buf.readUInt16BE(2);
        offset = 4;
      } else if (len === 127) {
        if (buf.length < 10) return;
        len = Number(buf.readBigUInt64BE(2));
        offset = 10;
      }
      const maskLen = masked ? 4 : 0;
      if (buf.length < offset + maskLen + len) return;
      const mask = masked ? buf.subarray(offset, offset + 4) : null;
      const body = Buffer.from(buf.subarray(offset + maskLen, offset + maskLen + len));
      buf = buf.subarray(offset + maskLen + len);
      if (masked && mask) {
        for (let i = 0; i < body.length; i++) body[i] ^= mask[i & 3];
      }
      if (op === 0x1) onText(body.toString("utf8"));
      if (op === 0x8) socket.end();
    }
  });
}

async function readBody(req) {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  return Buffer.concat(chunks);
}

const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "clipdrop-e2e-"));
const cfgPath = path.join(tmpDir, "config.json");
const saveDir = path.join(tmpDir, "downloads");

let authHash = null;
let pcSocket = null;
let registered = false;
const pendingAcks = new Map();

const server = http.createServer(async (req, res) => {
  const u = new URL(req.url, "http://127.0.0.1");
  if (req.method === "POST" && u.pathname === "/api/room/register") {
    const token = req.headers["x-pc-auth-token"] || "";
    const hash = await relaySha256(String(token));
    if (authHash && !constantTimeEqual(hash, authHash)) {
      res.writeHead(403, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: false, code: "UNAUTHORIZED" }));
      return;
    }
    authHash = hash;
    registered = true;
    res.writeHead(201, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ ok: true }));
    return;
  }

  if (req.method === "POST" && u.pathname === "/api/send") {
    if (!pcSocket) {
      res.writeHead(409, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: false, code: "DEVICE_OFFLINE" }));
      return;
    }
    const raw = await readBody(req);
    const ct = (req.headers["content-type"] || "").toLowerCase();
    let msgId;
    if (ct.includes("application/octet-stream")) {
      const hdrs = new Headers();
      for (const [k, v] of Object.entries(req.headers)) {
        if (typeof v === "string") hdrs.set(k, v);
      }
      const parsed = parseBinaryChunkHeaders(hdrs);
      assert.ok(!parsed.error, parsed.error);
      msgId = parsed.meta.msgId;
      const metaBytes = Buffer.from(JSON.stringify(parsed.meta), "utf8");
      const frame = Buffer.alloc(4 + metaBytes.length + raw.length);
      frame.writeUInt32BE(metaBytes.length, 0);
      metaBytes.copy(frame, 4);
      raw.copy(frame, 4 + metaBytes.length);
      pcSocket.write(encodeWsFrame(0x2, frame));
    } else {
      const env = JSON.parse(raw.toString("utf8"));
      msgId = env.msgId;
      pcSocket.write(encodeWsFrame(0x1, raw));
    }

    const ack = await new Promise((resolve) => {
      const timer = setTimeout(() => {
        pendingAcks.delete(msgId);
        resolve({ status: "timeout" });
      }, 3000);
      pendingAcks.set(msgId, (a) => {
        clearTimeout(timer);
        pendingAcks.delete(msgId);
        resolve(a);
      });
    });
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ ok: true, msgId, delivered: ack.status === "ok" ? 1 : 0, acks: [ack] }));
    return;
  }

  res.writeHead(404);
  res.end();
});

server.on("upgrade", async (req, socket) => {
  socket.on("error", () => {});
  const token = req.headers["x-pc-auth-token"] || "";
  const hash = await relaySha256(String(token));
  if (!authHash || !constantTimeEqual(hash, authHash)) {
    socket.write("HTTP/1.1 403 Forbidden\r\nContent-Type: application/json\r\n\r\n{\"code\":\"UNAUTHORIZED\"}");
    socket.destroy();
    return;
  }
  const accept = crypto.createHash("sha1").update(req.headers["sec-websocket-key"] + WS_GUID).digest("base64");
  socket.write(
    "HTTP/1.1 101 Switching Protocols\r\n" +
      "Upgrade: websocket\r\n" +
      "Connection: Upgrade\r\n" +
      `Sec-WebSocket-Accept: ${accept}\r\n\r\n`
  );
  pcSocket = socket;
  attachWsParser(socket, (text) => {
    try {
      const msg = JSON.parse(text);
      if (msg.type === "ack" && pendingAcks.has(msg.msgId)) {
        pendingAcks.get(msg.msgId)(msg);
      }
    } catch {
      // Ignore
    }
  });
  socket.on("close", () => {
    if (pcSocket === socket) pcSocket = null;
  });
});

let child;
try {
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  const { port } = server.address();
  const baseUrl = `http://127.0.0.1:${port}`;

  child = spawn(
    binPath,
    ["--headless", "--no-clipboard", "--relay-url", baseUrl, "--config", cfgPath, "--save-dir", saveDir, "--device-name", "E2E-TEST"],
    { stdio: ["ignore", "pipe", "pipe"] }
  );

  let logs = "";
  child.stdout.on("data", (d) => (logs += d.toString("utf8")));
  child.stderr.on("data", (d) => (logs += d.toString("utf8")));

  for (let i = 0; i < 60 && !(registered && pcSocket); i++) {
    await new Promise((r) => setTimeout(r, 100));
  }
  assert.ok(registered && pcSocket, `Desktop client failed to register/connect. Logs:\n${logs}`);

  // 1. Assert unauthorized /ws/pc upgrade is rejected with 403 UNAUTHORIZED
  const badStatus = await new Promise((resolve) => {
    const req = http.request({
      host: "127.0.0.1",
      port,
      path: "/ws/pc?roomId=evilroom000000000000&deviceId=evil-dev-01",
      headers: {
        Connection: "Upgrade",
        Upgrade: "websocket",
        "Sec-WebSocket-Version": "13",
        "Sec-WebSocket-Key": crypto.randomBytes(16).toString("base64"),
        "X-PC-Auth-Token": "wrong_token_0123456789abcdef0123456789"
      }
    });
    req.on("response", (res) => resolve(res.statusCode));
    req.on("error", () => resolve(0));
    req.end();
  });
  assert.equal(badStatus, 403, `Expected 403 for unauthorized WS upgrade, got ${badStatus}`);

  const cfg = JSON.parse(fs.readFileSync(cfgPath, "utf8"));
  const key = await importRoomKey(cfg.pairing.key, { extractable: false });
  assert.equal(key.extractable, false);

  // 2. Send encrypted text (stale createdTs, fresh transport ts inside AAD)
  const textMsgId = randomId(12);
  const textTs = Date.now();
  const textEnc = await encryptJson(
    key,
    { text: "E2E 语音快投验证 ✅", format: "plain", createdTs: textTs - 600000 },
    { roomId: cfg.pairing.roomId, msgType: "text", msgId: textMsgId, fileId: "-", chunkIndex: 0, ts: textTs }
  );
  const textRes = await fetch(`${baseUrl}/api/send`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      v: 1,
      type: "text",
      roomId: cfg.pairing.roomId,
      msgId: textMsgId,
      ts: textTs,
      iv: textEnc.ivBase64url,
      ciphertext: textEnc.ciphertextBase64url
    })
  });
  assert.equal(textRes.status, 200);
  const textOut = await textRes.json();
  assert.equal(textOut.delivered, 1, `Expected text ACK ok, got ${JSON.stringify(textOut)}`);

  // 3. Send 3-chunk file OUT OF ORDER [2, 0, 1] with malicious filename "..\..\con.txt"
  const fileData = Buffer.from("Chunk0-Data-0000Chunk1-Data-1111Chunk2-End", "utf8");
  const chunkSize = 16;
  const totalChunks = 3;
  const fileId = randomId(12);
  const fullSha = await sha256Hex(fileData);

  const metaMsgId = randomId(12);
  const metaTs = Date.now();
  const metaEnc = await encryptJson(
    key,
    {
      fileId,
      name: "..\\..\\con.txt",
      mime: "text/plain",
      size: fileData.length,
      chunkSize,
      totalChunks,
      sha256: fullSha,
      createdTs: metaTs
    },
    { roomId: cfg.pairing.roomId, msgType: "file-meta", msgId: metaMsgId, fileId, chunkIndex: 0, ts: metaTs }
  );
  const metaRes = await fetch(`${baseUrl}/api/send`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      v: 1,
      type: "file-meta",
      roomId: cfg.pairing.roomId,
      msgId: metaMsgId,
      fileId,
      ts: metaTs,
      iv: metaEnc.ivBase64url,
      ciphertext: metaEnc.ciphertextBase64url
    })
  });
  assert.equal((await metaRes.json()).delivered, 1);

  for (const idx of [2, 0, 1]) {
    const slice = fileData.subarray(idx * chunkSize, Math.min((idx + 1) * chunkSize, fileData.length));
    const msgId = randomId(12);
    const ts = Date.now();
    const encChunk = await encryptBytes(key, slice, {
      roomId: cfg.pairing.roomId,
      msgType: "file-chunk",
      msgId,
      fileId,
      chunkIndex: idx,
      ts
    });
    const chRes = await fetch(`${baseUrl}/api/send`, {
      method: "POST",
      headers: {
        "Content-Type": "application/octet-stream",
        "X-Envelope-Version": "1",
        "X-Msg-Type": "file-chunk",
        "X-Room-Id": cfg.pairing.roomId,
        "X-Msg-Id": msgId,
        "X-File-Id": fileId,
        "X-Chunk-Index": String(idx),
        "X-Total-Chunks": String(totalChunks),
        "X-Ts": String(ts),
        "X-IV": encChunk.ivBase64url
      },
      body: encChunk.ciphertext
    });
    const chOut = await chRes.json();
    assert.equal(chOut.delivered, 1, `Expected chunk ${idx} ACK ok, got ${JSON.stringify(chOut)}`);
  }

  const savedPath = path.join(saveDir, "_con.txt");
  assert.ok(fs.existsSync(savedPath), `Expected sanitized file at ${savedPath}. Logs:\n${logs}`);
  const savedBytes = fs.readFileSync(savedPath);
  assert.deepEqual(savedBytes, fileData);
  assert.equal(await sha256Hex(savedBytes), fullSha);

  if (process.platform === "win32") {
    const motw = fs.readFileSync(`${savedPath}:Zone.Identifier`, "utf8");
    assert.ok(motw.includes("ZoneId=3"), `Expected ZoneId=3 in MOTW, got ${motw}`);
  }

  console.log("E2E_INTEGRATION_PASS: auth=403, text=ok(stale createdTs accepted), file=_con.txt(out-of-order sha256+MOTW ok)");
} finally {
  if (pcSocket) {
    pcSocket.destroy();
    pcSocket = null;
  }
  if (child && !child.killed) {
    child.kill("SIGTERM");
    await new Promise((r) => child.once("exit", r));
  }
  server.close();
  fs.rmSync(tmpDir, { recursive: true, force: true });
}
