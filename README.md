<div align="center">

# ClipDrop

**Lightweight Zero-CGO Desktop Client + Zero-Install QR PWA + Zero-Knowledge End-to-End Encrypted (`AES-256-GCM`) Cross-Network Clipboard & File Transfer**

Two-way sync across Windows · macOS · Linux · Android / iOS browsers — instant clipboard text push and two-phase on-demand file transfer

**English** · [简体中文](README.zh-CN.md)

[![Release](https://img.shields.io/github/v/release/aliveyang/clipdrop?style=flat-square&color=0ea5e9)](https://github.com/aliveyang/clipdrop/releases)
[![Go](https://img.shields.io/badge/Go-Zero--CGO-00ADD8?style=flat-square&logo=go&logoColor=white)](https://go.dev/)
[![Cloudflare Workers](https://img.shields.io/badge/Relay-Cloudflare%20Workers-F38020?style=flat-square&logo=cloudflare&logoColor=white)](https://workers.cloudflare.com/)
[![E2EE](https://img.shields.io/badge/Crypto-AES--256--GCM-22c55e?style=flat-square)](#security-model)
[![License](https://img.shields.io/github/license/aliveyang/clipdrop?style=flat-square)](LICENSE)

[Key Features](#key-features) · [Transfer Protocol](#transfer-protocol) · [Quick Start](#quick-start) · [Security Model](#security-model) · [Development & Build](#development--build)

</div>

---

## Key Features

- **Instant Text to Clipboard**: Incoming text on desktop is immediately written to the system clipboard (with lock-screen queueing on Windows / macOS that flushes automatically upon unlock); the mobile PWA displays incoming text in real time with one-tap copy.
- **Two-Phase File Handshake + Concurrent Streaming**: Sending a file first broadcasts a lightweight encrypted offer (filename, size, sender, 5-minute countdown) **without writing to disk automatically**. Any online Windows, macOS, Linux, or mobile device can independently click **Accept** to stream chunks concurrently, while the sender can click **Cancel** at any time to abort immediately.
- **Paste Received Files with `Ctrl+V` / `⌘V`**: After confirming receipt, the desktop client verifies SHA-256, saves the file to `~/Downloads/ClipRelay/`, and copies the **actual file object** to the system clipboard (Windows `CF_HDROP` / macOS `NSPasteboard` `public.file-url` / Linux `text/uri-list`), ready to paste directly into chat apps, Finder, or browser upload inputs.
- **Unified Minimalist UI**: Desktop WebUI and mobile PWA share a unified minimalist design system that automatically follows the system light/dark theme. The all-in-one composer supports typing, one-click clipboard send, drag-and-drop or pasted files, plus desktop top-bar Do Not Disturb toggle and one-click history reuse.
- **Ultra-Light Single Binary / Native Menu Bar**: Windows (~7.6 MB) and Linux (~9.1 MB) ship as pure-Go zero-CGO single binaries (`amd64` / `arm64`); macOS ships as a native AppKit / `NSPasteboard` `.app` bundle (separate Apple Silicon `arm64` and Intel `amd64` builds, running silently in the menu bar with no Dock icon).
- **Zero-Knowledge End-to-End Encryption**: The room master key `K` lives only in the pairing URL `#` fragment and local devices; the relay forwards ciphertext in memory only and never persists payloads.

### Platform Capabilities

| Capability | Windows Desktop | macOS Desktop | Linux Desktop | Mobile / Web PWA |
| :--- | :---: | :---: | :---: | :---: |
| Send text / clipboard | ✅ | ✅ | ✅ | ✅ (incl. paste & send, Web Share Target) |
| Receive text | ✅ Auto-copy (with lock-screen queue) | ✅ Auto-copy (with lock-screen queue) | ✅ Auto-copy | ✅ Live cards + one-tap copy |
| Send files (Offer → on-demand push) | ✅ Up to 200 MB | ✅ Up to 200 MB | ✅ Up to 200 MB | ✅ Up to 200 MB |
| Receive files (accept to download) | ✅ Save + `Ctrl+V` file paste | ✅ Save + `⌘V` file paste | ✅ Save + `Ctrl+V` file paste | ✅ Browser download (>50 MB memory warning) |
| System tray & notifications | ✅ Native Win32 tray | ✅ Native AppKit menu bar + Notification Center | ✅ Pure-Go DBus tray | — (Add to Home Screen) |
| Downloaded file quarantine | ✅ NTFS `:Zone.Identifier` | ✅ `com.apple.quarantine` xattr | — | — |
| Offline text queue | — | — | — | ✅ Encrypted IndexedDB queue |

---

## Transfer Protocol

File transfers use a **zero-relay-storage real-time two-phase handshake**, preventing large files from being automatically written across every connected machine:

```mermaid
sequenceDiagram
    participant S as Sender (PC / Mobile)
    participant R as Cloudflare Relay (Zero Storage)
    participant A as Receiver A (e.g. Linux)
    participant B as Receiver B (e.g. Windows)

    S->>R: 1. Encrypted file-offer (filename / size / 5-min TTL)
    R-->>A: Push offer card + desktop notification
    R-->>B: Push offer card + desktop notification
    Note over A,B: No file chunks are transferred before clicking "Accept"
    A->>R: 2. User clicks "Accept" → send file-accept (targeted to sender)
    R-->>S: Forward file-accept
    S->>R: 3. Encrypted file-meta + binary file-chunk (targeted to A)
    R-->>A: Stream chunks → verify SHA-256 → save & copy file to clipboard
    Note over B: B is unaffected and can still independently accept within TTL
```

> **Edge behavior**: When the 5-minute TTL expires, only new accept requests are rejected while active transfers finish normally. If the sender clicks **Cancel** or disconnects, offer cards expire immediately across all devices and in-flight transfers abort.

---

## Quick Start

### Step 1: Deploy the Relay (Cloudflare Workers, Free Tier Ready)

> Use `wrangler.local.toml` (already in `.gitignore`) to keep your custom domain and private settings out of Git.

```powershell
cd relay/worker
npm install
npx wrangler login

# Copy template into a local private config (ignored by Git)
Copy-Item wrangler.toml wrangler.local.toml
# Optional: configure custom routes inside wrangler.local.toml

# Deploy the relay Worker (also serves the mobile PWA static assets)
npm run deploy:local
```

### Step 2: Launch the Desktop Client (Windows / macOS / Linux)

Download the package for your platform from [Releases](https://github.com/aliveyang/clipdrop/releases) or GitHub Actions artifacts:

- **Windows**: Double-click `clipdrop-windows-amd64.exe` (or `clipdrop-windows-arm64.exe` on ARM64). Runs silently in the system tray with no console window.
- **macOS**: Download the matching build for your CPU (`ClipDrop-macos-arm64.dmg` for Apple Silicon, `ClipDrop-macos-amd64.dmg` for Intel), drag `ClipDrop.app` into `Applications`, and launch it (runs in the top menu bar with no Dock icon).
  > For non-notarized (ad-hoc signed) builds, if macOS warns about an unverified developer or damaged app on first launch, run once:
  > ```bash
  > xattr -dr com.apple.quarantine /Applications/ClipDrop.app
  > ```
- **Linux**: Download `clipdrop-linux-amd64` or `clipdrop-linux-arm64`:
  ```bash
  chmod +x clipdrop-linux-amd64
  ./clipdrop-linux-amd64
  ```

<details>
<summary>Linux clipboard dependencies (click to expand)</summary>

- **Wayland**: Install `wl-clipboard` (provides `wl-copy` / `wl-paste`).
- **X11**: Install `xclip` or `xsel`.
- The tray icon uses pure-Go DBus (`StatusNotifierItem` + `DBusMenu`), compatible with GNOME (requires an AppIndicator extension) and KDE, with no GTK dependency.

</details>

### Step 3: Pair Devices

The control panel opens automatically on first launch:

1. Open **Settings**, enter your relay URL (e.g., `https://your-worker.workers.dev`), and save.
2. Switch to **Devices**:
   - **Pair a phone**: Scan the QR code with your phone camera or browser to pair automatically (supports "Add to Home Screen" as a standalone PWA).
   - **Link multiple computers (Windows / macOS / Linux)**: Expand **Link with another computer**, click **Generate invite code** on one machine, paste it into the input box on the other machine, and click **Join**.

<details>
<summary>Tray controls & CLI flags (click to expand)</summary>

**Tray menu**:
- Left-click tray icon: Open the control panel (all-in-one composer with `Ctrl+Enter` / `⌘↩` to send text, drag-and-drop or paste files, one-click send clipboard, plus top-bar Do Not Disturb toggle and Downloads folder shortcut).
- Right-click tray icon: Open panel / Send clipboard now / Open downloads folder / Do Not Disturb / Launch at login / Quit.

**CLI flags** (supports headless servers and automation scripts):

```text
--headless          Run without GUI, tray icon, or local WebUI
--silent            Start silently in the system tray without opening the window
--relay-url <url>   Override relay URL (also supports CLIPDROP_RELAY env var)
--save-dir <dir>    Override default download directory
--device-name <n>   Override local device display name
--config <path>     Use a custom config.json path
--no-clipboard      Disable writing to the real system clipboard (safe test mode)
--print-qr          Print the mobile pairing URL once and exit
--revoke            Revoke the current room on the relay and exit
--version           Print version and exit
```

</details>

---

## Security Model

ClipDrop uses **zero-knowledge encryption + least-privilege credential separation**:

| Credential | Held By | Stored on Relay | Scope |
| :--- | :--- | :--- | :--- |
| **Room Master Key `K`** (256-bit) | Desktop & Mobile PWA | **Never uploaded** | End-to-end `AES-256-GCM` encryption/decryption & AAD authentication |
| **`pcAuthToken`** | Desktop only (and PC invite codes) | `SHA-256` hash | Register room, desktop `/ws/pc` connection, revoke room `/api/room/revoke` |
| **`pwaAuthToken`** | Desktop & Mobile PWA (QR `#` fragment) | `SHA-256` hash | `/ws/pwa` connection only (verified via `Sec-WebSocket-Protocol`); **cannot revoke room** |

- **Zero-Storage Relay**: The Durable Object forwards WebSocket frames and ACKs strictly in memory without caching messages or files; offline targets receive `409 DEVICE_OFFLINE`.
- **Unauthorized Write Protection**: Receivers only accept `file-meta` / `file-chunk` frames for a `fileId` explicitly confirmed by the user; unaccepted transfers are rejected (`NOT_ACCEPTED`).
- **Local WebUI & File Hardening**: The embedded desktop WebUI binds strictly to a random `127.0.0.1` port and enforces `Host` / `Origin` checks and `HttpOnly; SameSite=Strict` cookies. Saved files undergo cross-platform filename sanitization and are tagged with Windows NTFS Mark-of-the-Web (`:Zone.Identifier`) or macOS `com.apple.quarantine`.
- **Non-Extractable Browser Keys**: The mobile PWA persists its `CryptoKey` in IndexedDB with `extractable: false` to reduce XSS key-exfiltration risk.

---

## Development & Build

<details>
<summary>Build from source (with optional baked-in default relay URL) and run test suites</summary>

### Build Single-File Binaries

```powershell
# Windows (outputs dist/clipdrop-windows-amd64.exe by default; supports -Arch amd64 / arm64)
pwsh -NoProfile -ExecutionPolicy Bypass -File scripts\build-windows.ps1
# Optional: specify architecture and bake in a default relay URL
pwsh -NoProfile -ExecutionPolicy Bypass -File scripts\build-windows.ps1 -Arch arm64 -RelayURL "https://your-worker.workers.dev"
```

```bash
# Linux (pure-Go zero-CGO; supports cross-compilation and ARCH=amd64 / arm64)
bash scripts/build-linux.sh
# Optional: specify architecture and bake in a default relay URL
ARCH=arm64 RELAY_URL="https://your-worker.workers.dev" bash scripts/build-linux.sh
```

```bash
# macOS (build on macOS or GitHub Actions macos-latest runner; supports ARCH=arm64 / amd64 / universal)
ARCH=arm64 bash scripts/build-macos.sh
ARCH=amd64 bash scripts/build-macos.sh
```

### Run Tests

```powershell
# 1. Cross-platform crypto & filename sanitization vectors (Node Web Crypto + Go stdlib)
pwsh -NoProfile -ExecutionPolicy Bypass -File scripts\verify-vectors.ps1

# 2. Relay Durable Object unit tests (PWA auth, file handshake, anti-loopback)
cd relay\worker; npm test

# 3. Go desktop unit tests (two-phase handshake, transfer safety limits, WebUI auth)
cd desktop; go test -v ./...

# 4. Mobile PWA transfer FSM & replay protection unit tests
node scripts/test-pwa-fsm.mjs
```

</details>

For deeper architecture details, see [Design Specification (中文)](docs/跨端快投-设计说明书.md) and [Implementation Plan (中文)](docs/实施计划方案.md).
