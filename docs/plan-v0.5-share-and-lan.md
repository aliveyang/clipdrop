# ClipDrop v0.5 Implementation Plan: Web Share Target & Opt-In LAN Direct HTTP

## Scope
1. **System Share Integration (PWA Web Share Target + Shortcuts + Opt-In OS Send-To Scripts)**
   - Upgrade `pwa/manifest.json` from `GET` text-only share target to `POST` `multipart/form-data` Web Share Target supporting `title`, `text`, `url`, and `files` (`*/*`).
   - Add 2 PWA home-screen `shortcuts` for quick actions (发剪贴板/文本 and 发文件).
   - Intercept `POST /share-target` inside `pwa/sw.js` strictly locally (zero network calls), persisting the payload into IndexedDB (`clipdrop-share-v1`) and redirecting with `303` to `./?shared=1`.
   - On startup in `pwa/app.js`, consume any pending share record, populate text/url into `#textInput` and/or trigger the existing encrypted file-offer flow for shared files, clean up the record, and strip `?shared=1` via `history.replaceState` while preserving `/r/<roomId>`.
   - Provide **opt-in** desktop Send-To scripts (`scripts/install-sendto-windows.ps1` and `scripts/install-desktop-linux.sh`) — never auto-installed on host.

2. **Opt-In PC↔PC LAN Direct HTTP with Automatic Relay Fallback**
   - Add opt-in config (`lan.enabled`, `lan.listen`, `lan.peerEndpoints`) and CLI flags (`--lan-enabled`, `--lan-listen`). **OFF by default** (`lan.enabled = false`) to avoid unexpected Windows Firewall prompts or open LAN ports.
   - Add `desktop/internal/client/lan.go` serving:
     - `GET /api/lan/ping` (authenticated via `X-PC-Auth-Token`, SHA-256 constant-time check): returns `{ok: true, deviceId, name}`.
     - `POST /api/lan/send` (authenticated via `X-PC-Auth-Token`, SHA-256 constant-time check): accepts the exact same JSON text/control envelope and binary `file-chunk` `X-*` header format as the Cloudflare Worker DO relay, enforcing strict body size caps (`413`) and feeding straight into the existing decrypt / `ReplayGuard` / `transfer.Manager` handlers.
   - On the sender side (`envelope_sender.go` / `offer_fsm.go`), when a target peer has an explicit `lanEndpoint` configured, probe `GET /api/lan/ping` with a `400ms` timeout; if reachable, send directly via `POST /api/lan/send`. On any probe/send network error or timeout, fall back transparently to the Cloudflare Worker DO relay.

## Explicit Security & Browser Boundaries
- **LAN listener OFF by default:** Zero listening sockets opened and zero Windows Firewall prompts unless the user explicitly opts in via config or CLI flags.
- **Same E2EE + Auth bar as Relay:** LAN Direct HTTP never transmits plaintext; it reuses exact existing AES-256-GCM envelopes, canonical AAD, `ReplayGuard`, and constant-time SHA-256 `X-PC-Auth-Token` verification.
- **Browser mixed-content boundary:** The hosted HTTPS PWA (`https://clip.fangyangs.com`) **cannot** `fetch("http://192.168.x.x:...")` due to browser mixed-content restrictions. Direct LAN HTTP intentionally targets **PC↔PC** (and self-hosted HTTP LAN PWA deployments only).
- **Zero network leakage on Share Target:** `POST /share-target` is intercepted completely inside the local Service Worker and never leaves the device until the user explicitly sends/confirms inside the app.

## Files Changed
### Commit 1 — Web Share Target, Shortcuts & Opt-In Send-To Scripts
- `docs/plan-v0.5-share-and-lan.md`
- `pwa/manifest.json`
- `pwa/sw.js`
- `pwa/share-target.js` (DOM-free share payload join/dedupe + IndexedDB consumer)
- `pwa/app.js`
- `scripts/install-sendto-windows.ps1`
- `scripts/install-desktop-linux.sh`
- `scripts/test-share-target.mjs`

### Commit 2 — Opt-In PC↔PC LAN Direct HTTP with Relay Fallback
- `desktop/internal/config/config.go`
- `desktop/cmd/clipdrop/main.go`
- `desktop/internal/client/lan.go`
- `desktop/internal/client/client.go`
- `desktop/internal/client/envelope_sender.go`
- `desktop/internal/client/offer_fsm.go`
- `desktop/internal/client/lan_test.go`

## Verification Plan
- `node --check` on modified JS files
- `node scripts/verify-vectors.mjs`
- `node scripts/test-pwa-fsm.mjs`
- `node scripts/test-share-target.mjs`
- `node --test relay/worker/test/room-do.test.mjs`
- `cd desktop && go vet ./... && go test ./...`
- Record actual test results below upon completion.


## 3. PWA as a First-Class Peer (Symmetric `PWA ↔ PWA` & `PC ↔ PWA`)
- **Uniform peer model:** Relay `/api/room/status` (authenticated) returns all online sockets with `deviceId`, `name`, `kind` (`"desktop"` or `"pwa"`), and `status`.
- **Echo exclusion:** `POST /api/send` excludes the sender via `X-Sender-Device-Id` / `senderDeviceId` / `deviceId` so broadcasting or targeting never loops back to the sender.
- **PWA UI & UX:**
  - Persistent `deviceId` and `deviceName` in IndexedDB (`pwa/storage.js`), sent on `/ws/pwa` connect (`Sec-WebSocket-Protocol` auth preserved).
  - Target selector excludes self and labels `[电脑]` vs `[手机]` via `pwa/peer-utils.js`.
  - Incoming text cards include one-tap **复制** plus a safe **打开链接** button (only for single `http://` / `https://` URLs).
  - Incoming `file-offer` displays sanitized filenames, soft warning above `50 MiB`, chunk reassembly with full-file SHA-256 verification, and Blob download cleanup.
  - `visibilitychange` listener reconnects `/ws/pwa` and refreshes peer status when returning to foreground.
- **Honest platform limitation:** Mobile browsers suspend background tabs and WebSockets; the receiving phone must keep the PWA open/awake during reception.

## Verification Results
- `node --check` on modified JS files (`pwa/sw.js`, `pwa/share-target.js`, `pwa/app.js`): **pass**
- `node scripts/verify-vectors.mjs`: **30/30 passed**
- `node scripts/test-pwa-fsm.mjs`: **6/6 passed**
- `node --test scripts/test-share-target.mjs`: **3/3 passed**
- `node --test scripts/test-pwa-peer.mjs`: **5/5 passed**
- `node --test relay/worker/test/room-do.test.mjs`: **6/6 passed**
- `cd desktop && go vet ./... && go test ./...`: **pass** (including `TestLANAuthRejectsMissingOrWrongToken`, `TestLANDirectTextAndBinaryChunkDelivery`, `TestLANUnreachableFallsBackToRelay`)
