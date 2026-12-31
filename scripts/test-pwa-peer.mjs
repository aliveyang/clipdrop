import test from "node:test";
import assert from "node:assert/strict";
import {
  base64UrlToBytes,
  decryptBytes,
  encryptJson,
  importRoomKey,
  randomId
} from "../pwa/crypto.js";
import { MemoryReceiveSink } from "../pwa/file-sink.js";
import {
  extractSafeHttpUrl,
  filterPeersExcludingSelf,
  formatPeerLabel,
  sanitizeDisplayFilename
} from "../pwa/peer-utils.js";
import { sha256Hex } from "../pwa/crypto.js";
import { ReplayGuard } from "../pwa/transfer-fsm.js";

test("filterPeersExcludingSelf and formatPeerLabel handle PC and PWA peers cleanly", () => {
  const peers = [
    { deviceId: "pwa-self", name: "My Phone", kind: "pwa", status: "online" },
    { deviceId: "pwa-other", name: "Tablet", kind: "pwa", status: "online" },
    { deviceId: "dev-win", name: "Windows", kind: "desktop", status: "locked" }
  ];
  const filtered = filterPeersExcludingSelf(peers, "pwa-self");
  assert.equal(filtered.length, 2);
  assert.deepEqual(
    filtered.map((p) => p.deviceId),
    ["pwa-other", "dev-win"]
  );
  assert.equal(formatPeerLabel(filtered[0]), "[手机] Tablet");
  assert.equal(formatPeerLabel(filtered[1]), "[电脑] Windows · 锁屏");
});

test("extractSafeHttpUrl allows only single http/https URLs and rejects dangerous schemes", () => {
  assert.equal(extractSafeHttpUrl("https://example.com/path?a=1"), "https://example.com/path?a=1");
  assert.equal(extractSafeHttpUrl("  http://192.168.1.5:8080/  "), "http://192.168.1.5:8080/");
  assert.equal(extractSafeHttpUrl("javascript:alert(1)"), "");
  assert.equal(extractSafeHttpUrl("data:text/html,<script>alert(1)</script>"), "");
  assert.equal(extractSafeHttpUrl("check https://example.com"), "");
  assert.equal(extractSafeHttpUrl("plain text"), "");
});

test("sanitizeDisplayFilename strips path separators and control/bidi characters", () => {
  assert.equal(sanitizeDisplayFilename("../../evil\u202e.txt"), "evil.txt");
  assert.equal(sanitizeDisplayFilename("C:\\temp\\report.pdf"), "report.pdf");
});

test("incoming encrypted text decrypts properly and ReplayGuard rejects replay", async () => {
  const keyBytes = crypto.getRandomValues(new Uint8Array(32));
  const keyB64 = Buffer.from(keyBytes)
    .toString("base64")
    .replace(/\+/g, "-")
    .replace(/\//g, "_")
    .replace(/=+$/g, "");
  const cryptoKey = await importRoomKey(keyB64, { extractable: false });
  const roomId = "RoomPeerTest1234567890";
  const msgId = randomId(12);
  const ts = Date.now();

  const enc = await encryptJson(
    cryptoKey,
    { text: "来自另一台手机的问候", format: "plain", createdTs: ts },
    { roomId, msgType: "text", msgId, fileId: "-", chunkIndex: 0, ts }
  );

  const guard = new ReplayGuard();
  assert.equal(guard.check(msgId, ts, ts), true);
  assert.equal(guard.check(msgId, ts, ts), false, "replayed msgId must be rejected");

  const plainBytes = await decryptBytes(
    cryptoKey,
    base64UrlToBytes(enc.ivBase64url),
    base64UrlToBytes(enc.ciphertextBase64url),
    { roomId, msgType: "text", msgId, fileId: "-", chunkIndex: 0, ts }
  );
  const parsed = JSON.parse(new TextDecoder().decode(plainBytes));
  assert.equal(parsed.text, "来自另一台手机的问候");
});

test("MemoryReceiveSink reassembles out-of-order chunks and verifies SHA-256", async () => {
  const c0 = new Uint8Array([1, 2, 3, 4]);
  const c1 = new Uint8Array([5, 6, 7, 8]);
  const c2 = new Uint8Array([9, 10]);
  const full = new Uint8Array([...c0, ...c1, ...c2]);
  const expectedSha = await sha256Hex(full.buffer);

  const sink = new MemoryReceiveSink({
    size: full.byteLength,
    chunkSize: 4,
    totalChunks: 3,
    sha256: expectedSha,
    mime: "application/octet-stream"
  });
  await sink.write(2, c2);
  await sink.write(0, c0);
  await sink.write(1, c1);
  const { blob, cleanup } = await sink.finalize();
  const got = new Uint8Array(await blob.arrayBuffer());
  assert.deepEqual(got, full);
  cleanup();
});
