import fs from "node:fs";
import path from "node:path";
import crypto from "node:crypto";
import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { deriveRoomSubkeys } from "../pwa/crypto.js";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(__dirname, "..");
const vectorsDir = path.join(repoRoot, "protocol", "vectors");
const readJson = (relPath) => JSON.parse(fs.readFileSync(path.join(repoRoot, relPath), "utf8"));

const fromB64Url = (s) => Buffer.from(s, "base64url");
const makeAad = ({ roomId, msgType, msgId, fileId, chunkIndex, ts }) =>
  `v1|${roomId}|${msgType}|${msgId}|${fileId}|${chunkIndex}|${ts}`;

const webCrypto = globalThis.crypto.subtle;
const enc = new TextEncoder();
const dec = new TextDecoder();

async function importAesKey(rawBytes) {
  return webCrypto.importKey("raw", rawBytes, { name: "AES-GCM" }, false, ["encrypt", "decrypt"]);
}

async function decryptWebCrypto(key, iv, ctTag, aadStr) {
  const plainBuf = await webCrypto.decrypt(
    { name: "AES-GCM", iv, additionalData: enc.encode(aadStr), tagLength: 128 },
    key,
    ctTag
  );
  return Buffer.from(plainBuf);
}

function sanitizeFilename(input, existing = [], maxLen = 180, fallback = "file") {
  // 1. Normalize backslash to slash before basename (prevents Windows traversal on Linux)
  const slashNorm = input.replace(/\\/g, "/");
  let name = path.posix.basename(slashNorm);
  // 2. Unicode NFC
  name = name.normalize("NFC");
  // 3. Strip control chars (0x00-0x1F, 0x7F) and bidi override/controls
  name = name.replace(/[\u0000-\u001f\u007f\u200e\u200f\u202a-\u202e\u2066-\u2069]/g, "");
  // 4. Replace Windows illegal chars with underscore
  name = name.replace(/[<>:"/\\|?*]/g, "_");
  // 5. Trim leading/trailing whitespace and trailing dots/spaces
  name = name.trim().replace(/[. ]+$/g, "");
  if (!name) name = fallback;
  // 6. Prefix Windows reserved device names (with or without extension)
  if (/^(CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9])(\..*)?$/i.test(name)) {
    name = `_${name}`;
  }
  // 7. Enforce max length preserving extension
  if (name.length > maxLen) {
    const ext = path.posix.extname(name);
    const stem = name.slice(0, name.length - ext.length);
    const allowedStem = Math.max(1, maxLen - ext.length);
    name = stem.slice(0, allowedStem) + ext;
  }
  // 8. Duplicate auto-suffix
  const existingSet = new Set(existing);
  if (!existingSet.has(name)) return name;
  const ext = path.posix.extname(name);
  const stem = name.slice(0, name.length - ext.length);
  for (let i = 1; i < 10000; i++) {
    const candidate = `${stem} (${i})${ext}`;
    if (!existingSet.has(candidate)) return candidate;
  }
  throw new Error("Unable to allocate unique filename");
}

let passed = 0;

// 1. Validate schema & error-codes JSON parse and required fields
const schema = readJson("protocol/envelope.schema.json");
const errorCodes = readJson("protocol/error-codes.json");
assert.equal(schema.$schema, "https://json-schema.org/draft/2020-12/schema");
for (const hdr of [
  "X-Envelope-Version", "X-Msg-Type", "X-Room-Id", "X-Msg-Id",
  "X-File-Id", "X-Chunk-Index", "X-Total-Chunks", "X-Ts", "X-IV"
]) {
  assert.ok(schema.$defs.BinaryChunkHeaders.required.includes(hdr), `Missing header in schema: ${hdr}`);
}
assert.ok(errorCodes.codes.some((c) => c.code === "UNAUTHORIZED" && c.httpStatus === 403));
passed++;

// 2. Text AES-256-GCM vectors (Web Crypto API)
const textVec = readJson("protocol/vectors/text-aes-gcm.json");
const key = await importAesKey(fromB64Url(textVec.keyBase64url));
const wrongKey = await importAesKey(fromB64Url(textVec.wrongKeyBase64url));

const textMap = new Map();
for (const c of textVec.positive) {
  textMap.set(c.name, c);
  const aad = makeAad(c);
  assert.equal(aad, c.aad);
  const plain = await decryptWebCrypto(key, fromB64Url(c.ivBase64url), fromB64Url(c.ciphertextBase64url), aad);
  assert.equal(dec.decode(plain), c.plaintextJson, `Text vector mismatch: ${c.name}`);
  passed++;
}

for (const n of textVec.negative) {
  const base = textMap.get(n.source);
  const ct = Buffer.from(fromB64Url(base.ciphertextBase64url));
  if (n.mutate === "flip_ciphertext_byte_0") ct[0] ^= 0xff;
  const aad = makeAad({ ...base, ...(n.override ?? {}) });
  const k = n.useWrongKey ? wrongKey : key;
  await assert.rejects(
    () => decryptWebCrypto(k, fromB64Url(base.ivBase64url), ct, aad),
    `Negative text vector unexpectedly succeeded: ${n.name}`
  );
  passed++;
}

// 3. File-chunk out-of-order WriteAt + post-assembly SHA-256 vectors
const fileVec = readJson("protocol/vectors/file-chunk-aes-gcm.json");
const fileKey = await importAesKey(fromB64Url(fileVec.keyBase64url));
const headerRegex = new RegExp(schema.$defs.BinaryChunkHeaders.properties["X-File-Id"].pattern);
const tmpPath = path.join(vectorsDir, ".tmp-reassembly-test.part");

try {
  const fd = fs.openSync(tmpPath, "w+");
  try {
    for (const idx of fileVec.arrivalOrder) {
      const ch = fileVec.chunks[idx];
      assert.ok(headerRegex.test(ch.headers["X-File-Id"]));
      const aad = makeAad({
        roomId: ch.headers["X-Room-Id"],
        msgType: ch.headers["X-Msg-Type"],
        msgId: ch.headers["X-Msg-Id"],
        fileId: ch.headers["X-File-Id"],
        chunkIndex: Number(ch.headers["X-Chunk-Index"]),
        ts: Number(ch.headers["X-Ts"])
      });
      assert.equal(aad, ch.aad);
      const plain = await decryptWebCrypto(
        fileKey,
        fromB64Url(ch.headers["X-IV"]),
        fromB64Url(ch.ciphertextBase64url),
        aad
      );
      assert.equal(plain.toString("base64url"), ch.plaintextBase64url);
      fs.writeSync(fd, plain, 0, plain.length, ch.offset);
    }
  } finally {
    fs.closeSync(fd);
  }
  const assembled = fs.readFileSync(tmpPath);
  const actualSha = crypto.createHash("sha256").update(assembled).digest("hex");
  assert.equal(assembled.length, fileVec.totalSize);
  assert.equal(actualSha, fileVec.expectedFullSha256);
  passed++;
} finally {
  if (fs.existsSync(tmpPath)) fs.unlinkSync(tmpPath);
}

for (const n of fileVec.negative) {
  const ch = fileVec.chunks[n.chunkIndex];
  let ct = Buffer.from(fromB64Url(ch.ciphertextBase64url));
  if (typeof n.truncateBytes === "number") ct = ct.subarray(0, ct.length - n.truncateBytes);
  if (typeof n.flipByte === "number") ct[n.flipByte] ^= 0xff;
  const aad = makeAad({
    roomId: fileVec.roomId,
    msgType: "file-chunk",
    msgId: ch.msgId,
    fileId: n.overrideFileId ?? fileVec.fileId,
    chunkIndex: ch.chunkIndex,
    ts: ch.ts
  });
  await assert.rejects(
    () => decryptWebCrypto(fileKey, fromB64Url(ch.ivBase64url), ct, aad),
    `Negative file-chunk vector unexpectedly succeeded: ${n.name}`
  );
  passed++;
}

// 4. Filename sanitization vectors
const fnVec = readJson("protocol/vectors/filename-sanitize.json");
for (const c of fnVec.cases) {
  const out = sanitizeFilename(c.input, c.existing, fnVec.maxFilenameLength, fnVec.fallbackName);
  if (c.expected !== undefined) {
    assert.equal(out, c.expected, `Filename sanitize mismatch [${c.name}]: got ${JSON.stringify(out)}`);
  }
  if (c.expectedMaxLen !== undefined) {
    assert.ok(out.length <= c.expectedMaxLen, `Filename exceeds maxLen [${c.name}]: ${out.length}`);
  }
  if (c.expectedSuffix !== undefined) {
    assert.ok(out.endsWith(c.expectedSuffix), `Filename lost suffix [${c.name}]: ${out}`);
  }
  passed++;
}

// 5. HKDF-SHA256 v2 subkey derivation vectors
const hkdfVec = readJson("protocol/vectors/hkdf-subkeys.json");
const seenSubkeys = new Map();
for (const c of hkdfVec.cases) {
  const derived = await deriveRoomSubkeys(hkdfVec.masterKeyBase64url, c.roomId);
  for (const [purpose, expectedHex] of Object.entries(c.expectedHex)) {
    const actualHex = Buffer.from(derived[purpose]).toString("hex");
    assert.equal(actualHex, expectedHex, `HKDF mismatch [${c.name}/${purpose}]`);
    assert.ok(!seenSubkeys.has(actualHex), `HKDF domain collision [${c.name}/${purpose}] with ${seenSubkeys.get(actualHex)}`);
    seenSubkeys.set(actualHex, `${c.name}/${purpose}`);
    passed++;
  }
}

console.log(`NODE_WEBCRYPTO_VECTORS_PASS: ${passed} checks passed`);
