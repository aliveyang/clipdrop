import { IncrementalSha256, sha256BlobStream } from "./sha256.js";

export const PARTIAL_META_TTL_MS = 30 * 60 * 1000;

function safePartPrefix(fileId) {
  return `clipdrop-rx-${String(fileId || "").replace(/[^A-Za-z0-9_-]/g, "")}`;
}

export async function loadPartialReceiveMeta(fileId, offer) {
  try {
    if (typeof navigator === "undefined" || !navigator.storage?.getDirectory) return [];
    const rootDir = await navigator.storage.getDirectory();
    const prefix = safePartPrefix(fileId);
    // Ensure partial data file exists
    await rootDir.getFileHandle(`${prefix}.part`);
    const metaHandle = await rootDir.getFileHandle(`${prefix}.meta.json`);
    const raw = await (await metaHandle.getFile()).text();
    const pm = JSON.parse(raw);
    if (!pm || pm.fileId !== fileId) return [];
    if (pm.size !== offer.size || pm.chunkSize !== offer.chunkSize) return [];
    if (
      offer.sha256 &&
      pm.sha256 &&
      String(pm.sha256).toLowerCase() !== String(offer.sha256).toLowerCase()
    ) {
      return [];
    }
    if (!Number.isFinite(pm.updatedAt) || Date.now() - pm.updatedAt > PARTIAL_META_TTL_MS) {
      await clearPartialReceiveFiles(fileId);
      return [];
    }
    const maxChunks = Number.isInteger(pm.totalChunks) ? pm.totalChunks : offer.totalChunks || 0;
    const seen = new Set();
    for (const idx of Array.isArray(pm.receivedChunks) ? pm.receivedChunks : []) {
      if (Number.isInteger(idx) && idx >= 0 && (maxChunks <= 0 || idx < maxChunks)) {
        seen.add(idx);
      }
    }
    return [...seen].sort((a, b) => a - b);
  } catch {
    return [];
  }
}

export async function clearPartialReceiveFiles(fileId) {
  try {
    if (typeof navigator === "undefined" || !navigator.storage?.getDirectory) return;
    const rootDir = await navigator.storage.getDirectory();
    const prefix = safePartPrefix(fileId);
    await rootDir.removeEntry(`${prefix}.part`).catch(() => {});
    await rootDir.removeEntry(`${prefix}.meta.json`).catch(() => {});
  } catch {
    // Ignore
  }
}

/**
 * Checks whether the browser supports Origin Private File System (OPFS) writable streams.
 */
export async function supportsOpfsStreaming() {
  try {
    if (typeof navigator === "undefined" || !navigator.storage?.getDirectory) return false;
    const root = await navigator.storage.getDirectory();
    return Boolean(root && typeof root.getFileHandle === "function");
  } catch {
    return false;
  }
}

/**
 * Fallback in-memory receive sink that still avoids the 2x-3x RAM spike of blob.arrayBuffer()
 * by hashing chunks incrementally.
 */
export class MemoryReceiveSink {
  constructor(meta) {
    this.meta = meta;
    this.chunks = new Array(meta.totalChunks);
    this.aborted = false;
  }

  async write(chunkIndex, plainBytes) {
    if (this.aborted) throw new Error("Sink aborted");
    this.chunks[chunkIndex] = plainBytes;
  }

  async finalize() {
    if (this.aborted) throw new Error("Sink aborted");
    let totalSize = 0;
    const hasher = new IncrementalSha256();
    for (let i = 0; i < this.chunks.length; i++) {
      const c = this.chunks[i];
      if (!c) throw new Error("缺失分块");
      totalSize += c.byteLength;
      hasher.update(c);
    }
    if (totalSize !== this.meta.size) {
      throw new Error("文件大小校验失败");
    }
    const actualSha = hasher.digestHex();
    if (actualSha.toLowerCase() !== this.meta.sha256.toLowerCase()) {
      throw new Error("SHA-256 校验不匹配");
    }
    const blob = new Blob(this.chunks, { type: this.meta.mime || "application/octet-stream" });
    this.chunks.length = 0;
    return { blob, cleanup: () => {} };
  }

  abort() {
    this.aborted = true;
    this.chunks.length = 0;
  }

  pause() {
    this.aborted = true;
    this.chunks.length = 0;
  }
}

/**
 * OPFS-backed receive sink: writes chunks directly to browser-managed disk storage
 * at offset = chunkIndex * chunkSize so peak RAM stays O(1) even for 200 MB files.
 */
class OpfsReceiveSink {
  constructor(meta, rootDir, fileName, metaFileName, fileHandle, writable, initialReceived = []) {
    this.meta = meta;
    this.rootDir = rootDir;
    this.fileName = fileName;
    this.metaFileName = metaFileName;
    this.fileHandle = fileHandle;
    this.writable = writable;
    this.receivedSet = new Set(initialReceived);
    const resuming = initialReceived.length > 0;
    this.seqHash = resuming ? null : new IncrementalSha256();
    this.nextSeqIdx = 0;
    this.aborted = false;
    this.closed = false;
    this._queue = Promise.resolve();
  }

  _enqueue(fn) {
    const next = this._queue.then(fn, fn);
    this._queue = next.catch(() => {});
    return next;
  }

  async _persistMeta() {
    try {
      const mh = await this.rootDir.getFileHandle(this.metaFileName, { create: true });
      const mw = await mh.createWritable();
      const sorted = [...this.receivedSet].sort((a, b) => a - b);
      await mw.write(
        JSON.stringify({
          fileId: this.meta.fileId,
          name: this.meta.name || "",
          size: this.meta.size,
          chunkSize: this.meta.chunkSize,
          totalChunks: this.meta.totalChunks,
          sha256: this.meta.sha256 || "",
          receivedChunks: sorted,
          updatedAt: Date.now()
        })
      );
      await mw.close();
    } catch {
      // Non-fatal metadata persistence error
    }
  }

  write(chunkIndex, plainBytes) {
    return this._enqueue(async () => {
      if (this.aborted || this.closed) throw new Error("Sink closed");
      const offset = chunkIndex * this.meta.chunkSize;
      await this.writable.write({ type: "write", position: offset, data: plainBytes });
      this.receivedSet.add(chunkIndex);
      if (this.seqHash) {
        if (chunkIndex === this.nextSeqIdx) {
          this.seqHash.update(plainBytes);
          this.nextSeqIdx += 1;
        } else {
          // Out-of-order chunk: fall back to streaming SHA-256 over the finalized OPFS File.
          this.seqHash = null;
        }
      }
      await this._persistMeta();
    });
  }

  finalize() {
    return this._enqueue(async () => {
      if (this.aborted) throw new Error("Sink aborted");
      if (!this.closed) {
        await this.writable.close();
        this.closed = true;
      }
      const file = await this.fileHandle.getFile();
      if (file.size !== this.meta.size) {
        await this._removeFile();
        throw new Error("文件大小校验失败");
      }
      const actualSha =
        this.seqHash && this.nextSeqIdx === this.meta.totalChunks
          ? this.seqHash.digestHex()
          : await sha256BlobStream(file);
      if (actualSha.toLowerCase() !== this.meta.sha256.toLowerCase()) {
        await this._removeFile();
        throw new Error("SHA-256 校验不匹配");
      }
      await this._removeMetaFile();
      return {
        blob: file,
        cleanup: () => {
          this._removeFile().catch(() => {});
        }
      };
    });
  }

  pause() {
    if (this.aborted) return;
    this.aborted = true;
    const closeP = this.closed ? Promise.resolve() : this.writable.close().catch(() => {});
    this.closed = true;
    closeP.finally(() => this._persistMeta().catch(() => {}));
  }

  abort() {
    if (this.aborted) return;
    this.aborted = true;
    const p = this.closed ? Promise.resolve() : this.writable.abort().catch(() => {});
    this.closed = true;
    p.finally(() => this._removeFile().catch(() => {}));
  }

  async _removeMetaFile() {
    try {
      await this.rootDir.removeEntry(this.metaFileName);
    } catch {
      // Ignore already removed
    }
  }

  async _removeFile() {
    try {
      await this.rootDir.removeEntry(this.fileName);
    } catch {
      // Ignore already removed
    }
    await this._removeMetaFile();
  }
}

export async function createReceiveSink(fileId, meta, options = {}) {
  try {
    if (typeof navigator !== "undefined" && navigator.storage?.getDirectory) {
      const rootDir = await navigator.storage.getDirectory();
      const prefix = safePartPrefix(fileId);
      const safeName = `${prefix}.part`;
      const metaName = `${prefix}.meta.json`;
      const resumeChunks = Array.isArray(options.resumeChunks) ? options.resumeChunks : [];
      const fileHandle = await rootDir.getFileHandle(safeName, { create: true });
      if (typeof fileHandle.createWritable === "function") {
        const writable = await fileHandle.createWritable(
          resumeChunks.length > 0 ? { keepExistingData: true } : undefined
        );
        return new OpfsReceiveSink(meta, rootDir, safeName, metaName, fileHandle, writable, resumeChunks);
      }
    }
  } catch {
    // Gracefully fall back to MemoryReceiveSink
  }
  return new MemoryReceiveSink(meta);
}
