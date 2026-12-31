import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { formatSharedText, normalizeShareRecord } from "../pwa/share-target.js";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const manifestPath = path.resolve(__dirname, "../pwa/manifest.json");

test("manifest.json declares POST multipart Web Share Target with files and 2 shortcuts", () => {
  const manifest = JSON.parse(fs.readFileSync(manifestPath, "utf8"));
  assert.ok(manifest.share_target, "share_target must be present");
  assert.equal(manifest.share_target.action, "./share-target");
  assert.equal(manifest.share_target.method, "POST");
  assert.equal(manifest.share_target.enctype, "multipart/form-data");
  assert.equal(manifest.share_target.params.title, "title");
  assert.equal(manifest.share_target.params.text, "text");
  assert.equal(manifest.share_target.params.url, "url");
  assert.ok(Array.isArray(manifest.share_target.params.files));
  assert.equal(manifest.share_target.params.files[0].name, "files");
  assert.deepEqual(manifest.share_target.params.files[0].accept, ["*/*"]);

  assert.ok(Array.isArray(manifest.shortcuts));
  assert.equal(manifest.shortcuts.length, 2);
  for (const sc of manifest.shortcuts) {
    assert.ok(sc.name && sc.url);
  }
});

test("formatSharedText joins title, text, and url cleanly while deduplicating", () => {
  assert.equal(
    formatSharedText({ title: "Article", text: "Check https://example.com", url: "https://example.com" }),
    "Article\nCheck https://example.com"
  );
  assert.equal(
    formatSharedText({ title: "  Hello ", text: "Hello", url: "https://example.com/a" }),
    "Hello\nhttps://example.com/a"
  );
  assert.equal(formatSharedText({ title: "", text: "   ", url: "" }), "");
});

test("normalizeShareRecord drops expired or empty records and keeps valid text/files", () => {
  const now = 1_000_000;
  assert.equal(normalizeShareRecord(null, now), null);
  assert.equal(normalizeShareRecord({ title: "old", expiresAt: now - 1 }, now), null);
  assert.equal(normalizeShareRecord({ title: " ", text: "", url: "", files: [] }, now), null);

  const fakeFile = { name: "photo.jpg", size: 1234 };
  const valid = normalizeShareRecord(
    { title: "Photo", text: "", url: "", files: [fakeFile, null], expiresAt: now + 60_000 },
    now
  );
  assert.deepEqual(valid, { text: "Photo", files: [fakeFile] });
});
