import { IncrementalSha256, sha256BlobStream } from "./sha256.js";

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
}

/**
 * OPFS-backed receive sink: writes chunks directly to browser-managed disk storage
 * at offset = chunkIndex * chunkSize so peak RAM stays O(1) even for 200 MB files.
 */
class OpfsReceiveSink {
  constructor(meta, rootDir, fileName, fileHandle, writable) {
    this.meta = meta;
    this.rootDir = rootDir;
    this.fileName = fileName;
    this.fileHandle = fileHandle;
    this.writable = writable;
    this.seqHash = new IncrementalSha256();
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

  write(chunkIndex, plainBytes) {
    return this._enqueue(async () => {
      if (this.aborted || this.closed) throw new Error("Sink closed");
      const offset = chunkIndex * this.meta.chunkSize;
      await this.writable.write({ type: "write", position: offset, data: plainBytes });
      if (this.seqHash) {
        if (chunkIndex === this.nextSeqIdx) {
          this.seqHash.update(plainBytes);
          this.nextSeqIdx += 1;
        } else {
          // Out-of-order chunk: fall back to streaming SHA-256 over the finalized OPFS File.
          this.seqHash = null;
        }
      }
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
      return {
        blob: file,
        cleanup: () => {
          this._removeFile().catch(() => {});
        }
      };
    });
  }

  abort() {
    if (this.aborted) return;
    this.aborted = true;
    const p = this.closed ? Promise.resolve() : this.writable.abort().catch(() => {});
    this.closed = true;
    p.finally(() => this._removeFile().catch(() => {}));
  }

  async _removeFile() {
    try {
      await this.rootDir.removeEntry(this.fileName);
    } catch {
      // Ignore already removed
    }
  }
}

export async function createReceiveSink(fileId, meta) {
  try {
    if (typeof navigator !== "undefined" && navigator.storage?.getDirectory) {
      const rootDir = await navigator.storage.getDirectory();
      const safeName = `clipdrop-rx-${fileId.replace(/[^A-Za-z0-9_-]/g, "")}.part`;
      const fileHandle = await rootDir.getFileHandle(safeName, { create: true });
      if (typeof fileHandle.createWritable === "function") {
        const writable = await fileHandle.createWritable();
        return new OpfsReceiveSink(meta, rootDir, safeName, fileHandle, writable);
      }
    }
  } catch {
    // Gracefully fall back to MemoryReceiveSink
  }
  return new MemoryReceiveSink(meta);
}
