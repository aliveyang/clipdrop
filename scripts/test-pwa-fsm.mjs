import test from "node:test";
import assert from "node:assert/strict";
import {
  OFFER_STATUS,
  RECEIVE_STALL_TIMEOUT_MS,
  ReplayGuard,
  TransferStore,
  buildAcceptPayload
} from "../pwa/transfer-fsm.js";
import { IncrementalSha256, sha256BlobStream } from "../pwa/sha256.js";
import { MemoryReceiveSink } from "../pwa/file-sink.js";
import { sha256Hex } from "../pwa/crypto.js";

const VALID_SHA = "a".repeat(64);

test("TransferStore incoming FSM prevents late rollback after early file-meta and enforces chunk invariants", () => {
  const store = new TransferStore();
  const now = 1_700_000_000_000;

  store.receiveOffer(
    {
      fileId: "file-fsm-0001",
      name: "doc.bin",
      size: 15,
      chunkSize: 10,
      totalChunks: 2,
      sha256: VALID_SHA,
      senderDeviceId: "dev-sender",
      expiresAt: now + 60_000
    },
    "dev-sender",
    now
  );

  // Reject meta before accept
  assert.equal(
    store.registerIncomingMeta({
      fileId: "file-fsm-0001",
      size: 15,
      chunkSize: 10,
      totalChunks: 2,
      sha256: VALID_SHA
    }).code,
    "NOT_ACCEPTED"
  );

  // Begin accept -> ACCEPTING
  const acc = store.beginAccept("file-fsm-0001", now);
  assert.equal(acc.ok, true);
  assert.equal(store.incoming.get("file-fsm-0001").status, OFFER_STATUS.ACCEPTING);

  // Early file-meta transitions ACCEPTING -> RECEIVING
  const metaRes = store.registerIncomingMeta({
    fileId: "file-fsm-0001",
    size: 15,
    chunkSize: 10,
    totalChunks: 2,
    sha256: VALID_SHA
  });
  assert.equal(metaRes.ok, true);
  assert.equal(store.incoming.get("file-fsm-0001").status, OFFER_STATUS.RECEIVING);

  // Late rollbackAccept must NOT revert RECEIVING back to PENDING
  assert.equal(store.rollbackAccept("file-fsm-0001", "late timeout"), false);
  assert.equal(store.incoming.get("file-fsm-0001").status, OFFER_STATUS.RECEIVING);

  // Reject wrong mid-chunk length
  assert.equal(store.recordIncomingChunk("file-fsm-0001", 0, new Uint8Array(5)).code, "INVALID_ENVELOPE");

  // Accept valid chunks + deduplicate duplicate chunk
  const c0 = store.recordIncomingChunk("file-fsm-0001", 0, new Uint8Array(10));
  assert.equal(c0.ok, true);
  assert.equal(c0.complete, false);
  const c0Dup = store.recordIncomingChunk("file-fsm-0001", 0, new Uint8Array(10));
  assert.equal(c0Dup.ok, true);
  assert.equal(c0Dup.duplicate, true);
  assert.equal(store.incoming.get("file-fsm-0001").receivedChunks, 1);

  const c1 = store.recordIncomingChunk("file-fsm-0001", 1, new Uint8Array(5));
  assert.equal(c1.ok, true);
  assert.equal(c1.complete, true);
  store.completeIncoming("file-fsm-0001");
  assert.equal(store.incoming.get("file-fsm-0001").status, OFFER_STATUS.DONE);
  assert.equal(store.incoming.get("file-fsm-0001").transfer, null);
});

test("TransferStore outgoing FSM deduplicates same-receiver file-accept and cleans up on disconnect", () => {
  const store = new TransferStore();
  const now = 1_700_000_000_000;

  store.addOutgoing(
    { fileId: "out-0001", name: "a.zip", size: 20, chunkSize: 10, totalChunks: 2, expiresAt: now + 60_000 },
    {},
    ""
  );

  const s1 = store.beginOutgoingStream("out-0001", "peer-A", now);
  assert.equal(s1.ok, true);
  assert.equal(s1.duplicate, false);

  // Duplicate accept from same peer is idempotent
  const s1Dup = store.beginOutgoingStream("out-0001", "peer-A", now);
  assert.equal(s1Dup.ok, true);
  assert.equal(s1Dup.duplicate, true);
  assert.equal(store.outgoing.get("out-0001").activeTransfers, 1);

  // Disconnect aborts controller
  store.abortAllOnDisconnect();
  assert.equal(s1.controller.signal.aborted, true);
  assert.equal(store.outgoing.get("out-0001").cancelled, true);
});

test("ReplayGuard enforces window and amortized O(1) cleanup", () => {
  const guard = new ReplayGuard(5 * 60 * 1000);
  const base = 1_700_000_000_000;

  for (let i = 0; i < 120; i++) {
    const id = `m-${i}`;
    const now = base + i * 1000;
    assert.equal(guard.check(id, now, now), true);
    assert.equal(guard.check(id, now, now), false);
  }
  assert.equal(guard.check("too-old", base - 400_000, base), false);
  assert.equal(guard.check("m-0", base + 400_000, base + 400_000), true);
});

test("IncrementalSha256 and sha256BlobStream match Web Crypto across edge and random sizes", async () => {
  const sizes = [0, 1, 55, 56, 63, 64, 65, 127, 128, 129, 4096, 131_077];
  for (const size of sizes) {
    const data = new Uint8Array(size);
    for (let i = 0; i < size; i++) data[i] = (i * 131 + 17) & 0xff;

    const expected = await sha256Hex(data);

    // Feed in uneven pieces to exercise internal 64-byte block buffer boundaries
    const inc = new IncrementalSha256();
    let off = 0;
    let step = 7;
    while (off < data.byteLength) {
      const end = Math.min(data.byteLength, off + step);
      inc.update(data.subarray(off, end));
      off = end;
      step = (step * 3) % 97 + 1;
    }
    assert.equal(inc.digestHex(), expected, `IncrementalSha256 mismatch at size=${size}`);

    const blob = new Blob([data]);
    const streamed = await sha256BlobStream(blob, 1024);
    assert.equal(streamed, expected, `sha256BlobStream mismatch at size=${size}`);
  }
});

test("MemoryReceiveSink reassembles out-of-order chunks and rejects corrupted hash", async () => {
  const payload = new TextEncoder().encode("clipdrop-streaming-sink-verification-payload");
  const expectedSha = await sha256Hex(payload);
  const meta = {
    fileId: "sink-test-001",
    name: "verify.txt",
    mime: "text/plain",
    size: payload.byteLength,
    chunkSize: 16,
    totalChunks: Math.ceil(payload.byteLength / 16),
    sha256: expectedSha
  };

  const sink = new MemoryReceiveSink(meta);
  // Write out of order
  await sink.write(2, payload.subarray(32));
  await sink.write(0, payload.subarray(0, 16));
  await sink.write(1, payload.subarray(16, 32));
  const { blob } = await sink.finalize();
  assert.equal(await blob.text(), "clipdrop-streaming-sink-verification-payload");

  // Corrupted byte must fail hash check
  const badSink = new MemoryReceiveSink(meta);
  const corrupted = new Uint8Array(payload.subarray(0, 16));
  corrupted[0] ^= 0xff;
  await badSink.write(0, corrupted);
  await badSink.write(1, payload.subarray(16, 32));
  await badSink.write(2, payload.subarray(32));
  await assert.rejects(() => badSink.finalize(), /SHA-256/);
});

test("TransferStore begin/commit chunk protocol prevents early or duplicate finalize under concurrent writes", () => {
  const store = new TransferStore();
  const now = 1_700_000_000_000;
  store.receiveOffer(
    {
      fileId: "conc-0001",
      name: "c.bin",
      size: 20,
      chunkSize: 10,
      totalChunks: 2,
      sha256: VALID_SHA,
      senderDeviceId: "sender",
      expiresAt: now + 60_000
    },
    "sender",
    now
  );
  store.beginAccept("conc-0001", now);
  store.registerIncomingMeta({
    fileId: "conc-0001",
    size: 20,
    chunkSize: 10,
    totalChunks: 2,
    sha256: VALID_SHA
  });

  // Both chunks begin concurrently before either finishes async write
  const b0 = store.beginIncomingChunk("conc-0001", 0, new Uint8Array(10));
  const b1 = store.beginIncomingChunk("conc-0001", 1, new Uint8Array(10));
  assert.equal(b0.ok && !b0.duplicate, true);
  assert.equal(b1.ok && !b1.duplicate, true);

  // Duplicate arrival while chunk 0 is still writing must be treated as duplicate
  const b0Dup = store.beginIncomingChunk("conc-0001", 0, new Uint8Array(10));
  assert.equal(b0Dup.ok && b0Dup.duplicate, true);

  // Chunk 1 finishes writing first -> must NOT finalize while chunk 0 is still writing
  const c1 = store.commitIncomingChunk("conc-0001", 1);
  assert.equal(c1.shouldFinalize, false);

  // Chunk 0 finishes -> shouldFinalize becomes true exactly once
  const c0 = store.commitIncomingChunk("conc-0001", 0);
  assert.equal(c0.shouldFinalize, true);

  // Re-commit / late retry while finalizing must NOT trigger a second finalize
  const c0Again = store.commitIncomingChunk("conc-0001", 0);
  assert.equal(c0Again.shouldFinalize, false);
});

test("TransferStore expireStalledIncoming aborts stuck RECEIVING/ACCEPTING offers and cleans up sink", () => {
  const store = new TransferStore();
  const t0 = 1_700_000_000_000;
  let abortedCount = 0;
  const mockSink = { abort() { abortedCount += 1; } };

  store.receiveOffer(
    {
      fileId: "stall-0001",
      name: "stuck.bin",
      size: 20,
      chunkSize: 10,
      totalChunks: 2,
      sha256: VALID_SHA,
      senderDeviceId: "sender",
      expiresAt: t0 + 120_000
    },
    "sender",
    t0
  );
  store.beginAccept("stall-0001", t0);
  store.registerIncomingMeta(
    { fileId: "stall-0001", size: 20, chunkSize: 10, totalChunks: 2, sha256: VALID_SHA },
    mockSink,
    t0 + 1_000
  );

  // Progress at t0+10_000 resets inactivity timer
  const b0 = store.beginIncomingChunk("stall-0001", 0, new Uint8Array(10));
  assert.equal(b0.ok, true);
  store.commitIncomingChunk("stall-0001", 0, t0 + 10_000);

  // Just before timeout: still receiving
  assert.equal(store.expireStalledIncoming(t0 + 10_000 + RECEIVE_STALL_TIMEOUT_MS - 1), false);
  assert.equal(store.incoming.get("stall-0001").status, OFFER_STATUS.RECEIVING);
  assert.equal(abortedCount, 0);

  // At timeout: paused cleanly (preserves partial for resume), sink.pause() invoked if present
  assert.equal(store.expireStalledIncoming(t0 + 10_000 + RECEIVE_STALL_TIMEOUT_MS), true);
  const stuck = store.incoming.get("stall-0001");
  assert.equal(stuck.status, OFFER_STATUS.CANCELLED);
  assert.equal(stuck.transfer, null);
  assert.equal(abortedCount, 1);
  assert.ok(stuck.error.includes("超时"));
});

test("TransferStore resumable transfers track initialReceivedChunks, pause vs abort sink, and build backwards-compatible accept payload", () => {
  // Backwards-compatible payload omits receivedChunks when empty
  assert.deepEqual(buildAcceptPayload("f1", "d1", "Phone", []), {
    fileId: "f1",
    receiverDeviceId: "d1",
    receiverName: "Phone"
  });
  assert.deepEqual(buildAcceptPayload("f1", "d1", "Phone", [2, 0, 2, -1]), {
    fileId: "f1",
    receiverDeviceId: "d1",
    receiverName: "Phone",
    receivedChunks: [0, 2]
  });

  const store = new TransferStore();
  const t0 = 1_700_000_000_000;
  let paused = 0;
  let aborted = 0;
  const sink = {
    pause() { paused += 1; },
    abort() { aborted += 1; }
  };

  store.receiveOffer(
    {
      fileId: "resume-0001",
      name: "r.bin",
      size: 25,
      chunkSize: 10,
      totalChunks: 3,
      sha256: VALID_SHA,
      senderDeviceId: "sender",
      expiresAt: t0 + 120_000
    },
    "sender",
    t0
  );
  store.beginAccept("resume-0001", t0);
  const reg = store.registerIncomingMeta(
    { fileId: "resume-0001", size: 25, chunkSize: 10, totalChunks: 3, sha256: VALID_SHA },
    sink,
    t0,
    [0, 2]
  );
  assert.equal(reg.ok, true);
  assert.equal(store.incoming.get("resume-0001").receivedChunks, 2);
  assert.deepEqual(store.listReceivedChunks("resume-0001"), [0, 2]);

  // Duplicate already-received chunk is ignored
  const dup = store.beginIncomingChunk("resume-0001", 0, new Uint8Array(10));
  assert.equal(dup.ok && dup.duplicate, true);

  // Stall timeout pauses sink (retains partial) instead of aborting
  assert.equal(store.expireStalledIncoming(t0 + RECEIVE_STALL_TIMEOUT_MS), true);
  assert.equal(paused, 1);
  assert.equal(aborted, 0);

  // Explicit dismiss calls abort()
  store.incoming.get("resume-0001").status = OFFER_STATUS.PENDING;
  store.beginAccept("resume-0001", t0);
  const reg2 = store.registerIncomingMeta(
    { fileId: "resume-0001", size: 25, chunkSize: 10, totalChunks: 3, sha256: VALID_SHA },
    sink,
    t0,
    [0, 2]
  );
  assert.equal(reg2.ok, true);
  store.dismissIncoming("resume-0001");
  assert.equal(aborted, 1);
});
