# ClipDrop A+ Hardening Plan

**Baseline:** `d6557ce` (2027-01-01)  
**Target:** `v0.5.0` production-grade cross-device E2EE relay client, PWA, and Cloudflare Durable Object Worker.

## Goals

1. Eliminate all remaining desktop OS/WS/transfer hang and resource-exhaustion paths.
2. Ensure Linux/macOS/Windows lock-state and unlock status synchronization work identically (`online` ↔ `locked` transitions + buffered flush).
3. Harden PWA transport retries, timeouts, and offline caching, plus Worker rate-limit durability across Durable Object hibernation/eviction.
4. Prepare versioned HKDF-SHA256 subkey derivation (`v2`-ready for `text`, `chunk`, `lan`, `auth`) without breaking live `v1` paired devices.
5. Expand CI and local E2E smoke coverage so regressions are caught before release.

## Backwards-Compatibility Strategy

- **Active wire format stays `v1` by default.** Existing room keys, QR pairing URLs, pre-v0.5 Cloudflare Workers, and currently paired Android/desktop devices continue working untouched.
- **HKDF-SHA256 `v2` subkey helpers are additive.** Both Go (`desktop/internal/protocol`) and JS (`pwa/crypto.js`) expose deterministic subkey derivation (`text`, `chunk`, `lan`, `auth`) verified against shared vectors, but no live traffic switches until an explicit `v2` opt-in cutover is performed.
- **Auth rollout tolerance.** Desktop and PWA already attach `X-PC-Auth-Token` / `X-PWA-Auth-Token`; pre-v0.5 Workers ignore them cleanly, while v0.5+ Workers enforce them with constant-time SHA-256 comparison.

## Milestones

### M1 — Plan Document (`docs/plan-a-plus-hardening.md`)
- Document goals, compatibility strategy, milestones, rollout order, and verification gates.

### M2 — Desktop Robustness, Unlock Status Sync & Sanitized Diagnostics
- Sync `locked ↔ online` transitions in `desktop/internal/client/client.go` & `session.go` so unlocking flushes `lockBuf` and emits `sendStatusFrame("online")` + `setStatus("online")`.
- Fix `desktop/internal/client/ws.go` `Close()` to close `c.conn` cleanly with a short deadline (`500ms`) so blackholed sockets cannot stall shutdown for 10–20s.
- Log failed `ws.WriteText` in `sendStatusFrame` / `sendAck`.
- Replace string-matching in `desktop/internal/client/lan.go` `shouldFallbackFromLAN` with a typed `HTTPError{StatusCode}` alongside `RateLimitError`.
- Enforce `maxActiveTransfers = 8` in `desktop/internal/transfer/manager.go` `RegisterMeta`.
- Bound `exec.Command` with `exec.CommandContext` + `WaitDelay` in `clipboard_darwin_nocgo.go` and `autostart_darwin.go`.
- Add a sanitized diagnostics snapshot (`/api/diagnostics` in WebUI, zero secrets/keys/tokens).

### M3 — PWA & Relay Worker Hardening
- `pwa/transport.js`: add `AbortSignal.timeout(...)` on fetches, fail fast on non-retryable `4xx` (`400`/`403`/`409`/`413`), honor capped `Retry-After` on `429`, and add `0–400ms` WS reconnect jitter.
- `pwa/sw.js`: add `.catch(() => {})` around background `cache.put(...)` calls.
- `relay/worker/src/room-do.mjs`: make `peer-offline` `msgId` unique beyond `Date.now()`-only, and persist rate-limit `buckets` with throttling so hibernation/eviction preserves burst limits.

### M4 — Versioned HKDF-SHA256 Subkey Helpers & CI/E2E Smoke
- Add HKDF-SHA256 subkey derivation (`text`, `chunk`, `lan`, `auth`) in `desktop/internal/protocol` and `pwa/crypto.js` with shared test vectors checked by both `scripts/verify-vectors.mjs` and `go test ./internal/protocol`.
- Update `.github/workflows/build-desktop.yml`: run `node --test relay/worker/test/room-do.test.mjs`, fix stale `0.3.0` macOS fallback version, and run `scripts/test-e2e-smoke.mjs`.
- Add `scripts/test-e2e-smoke.mjs` covering Worker `403` auth enforcement, text send, out-of-order chunk reassembly, and lock-buffer flush semantics.

### M5 — Verification & Local Deploy (Lenovo Ubuntu)
- Run `go vet ./...`, `go test -race ./...`, cross-compile check `GOOS=darwin GOARCH=arm64 go build ./...`, `node --check`, and all Node/Worker/E2E tests.
- Back up `/home/yang/app/clipdrop-linux-amd64` to `.bak-d6557ce`, build from HEAD, atomically swap, restart `clipdrop.service`, and verify healthy live status.

## Rollout Order (Manual Steps After Local Verification)

1. **GitHub push:** `git push origin master` after reviewing the 4 atomic milestone commits.
2. **Desktop hosts:** Update Lenovo Ubuntu (completed in M5) and Windows Mechrevo (`>=` M4 commit) so all desktop clients send auth headers and include robustness fixes.
3. **PWA:** Refresh/reopen installed PWA once the Worker deploys so `sw.js` picks up the new assets.
4. **Cloudflare Worker (`v0.5.0`):** Run `wrangler deploy` in `relay/worker/` and verify unauthenticated `/api/room/status` returns `403 UNAUTHORIZED` while authenticated phone → PC sends succeed.
5. **Optional `v2` HKDF Cutover (Future):**
   - Step 1: Ship `v2` dual-accept behind an opt-in config flag on desktop + PWA + Worker.
   - Step 2: Re-pair or migrate rooms explicitly to `v2` (deriving independent `text`, `chunk`, `lan`, `auth` subkeys from the room root key).
   - Step 3: Deprecate `v1` single-key mode only after all active devices confirm `v2`.

## Verification Criteria

- `go vet ./...` and `go test -race ./...` pass on Linux (and `GOOS=darwin GOARCH=arm64 go build ./...` compiles cleanly).
- All Node tests (`verify-vectors.mjs`, `test-pwa-fsm.mjs`, `test-share-target.mjs`, `test-pwa-peer.mjs`, `room-do.test.mjs`, `test-e2e-smoke.mjs`) pass with exit code `0`.
- `clipdrop.service` is `active (running)` with zero unexpected errors and accurate `online`/`locked` status on `https://clip.fangyangs.com/api/room/status`.
- `/api/diagnostics` returns valid JSON containing no secrets, room keys, or auth tokens.
