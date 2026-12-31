<div align="center">

# 跨端快投 · ClipDrop

**极轻零 CGO 桌面客户端 + 零安装扫码 PWA + 零知识端到端加密（`AES-256-GCM`）的跨网快投工具**

Windows · macOS · Linux · Android / iOS 浏览器全端双向互通，文字即发即贴，文件两阶段确认按需传输

[English](README.md) · **简体中文**

[![Release](https://img.shields.io/github/v/release/aliveyang/clipdrop?style=flat-square&color=0ea5e9)](https://github.com/aliveyang/clipdrop/releases)
[![Go](https://img.shields.io/badge/Go-Zero--CGO-00ADD8?style=flat-square&logo=go&logoColor=white)](https://go.dev/)
[![Cloudflare Workers](https://img.shields.io/badge/Relay-Cloudflare%20Workers-F38020?style=flat-square&logo=cloudflare&logoColor=white)](https://workers.cloudflare.com/)
[![E2EE](https://img.shields.io/badge/Crypto-AES--256--GCM-22c55e?style=flat-square)](#安全模型)
[![License](https://img.shields.io/github/license/aliveyang/clipdrop?style=flat-square)](LICENSE)

[核心特性](#核心特性) · [传输机制](#传输机制) · [快速开始](#快速开始) · [安全模型](#安全模型) · [开发与构建](#开发与构建)

</div>

---

## 核心特性

- **文字秒达剪贴板**：桌面端收到文字立即写入系统剪贴板（支持 Windows / macOS 锁屏暂存、解锁自动写入）；手机 PWA 在线时同步展示文字列表，点击整行即可一键复制。
- **文件两阶段握手 + 并发流式传输**：发文件先广播轻量通知（文件名、大小、来源、5 分钟倒计时），**不自动落盘**；Windows、macOS、Linux、手机谁需要谁点「接收」，支持多端独立并发分片拉取，也支持发送端随时点「取消」立即中止传输。
- **收到文件即 `Ctrl+V` / `⌘V`**：桌面端确认接收后自动校验 SHA-256 并保存至 `~/Downloads/ClipRelay/`，默认以**文件本体**写入系统剪贴板（Windows `CF_HDROP` / macOS `NSPasteboard` `public.file-url` / Linux `text/uri-list`），在微信、飞书、Finder、浏览器上传框直接 `Ctrl+V` / `⌘V` 即可粘贴。
- **双端统一极简界面**：桌面 WebUI 与手机 PWA 共享统一极简设计系统，自动跟随系统浅色/暗色主题；一体化发送框支持直接输入、一键发剪贴板、拖入或粘贴文件，桌面端支持顶栏一键切换免打扰与整行点击复用历史。
- **极轻单文件 / 原生菜单栏体验**：Windows（~7.6 MB）与 Linux（~9.1 MB）为纯 Go 零 CGO 单文件（按 `amd64` / `arm64` 分包）；macOS 为原生 AppKit / `NSPasteboard` `.app`（按 Apple Silicon `arm64` 与 Intel `amd64` 独立分包，无 Dock 图标静默驻留菜单栏）。
- **零知识端到端加密**：房间主密钥 `K` 仅存于配对链接 `#` 片段与本地设备中，中继只转发密文、零落盘存储。

### 全端能力一览

| 能力 | Windows 桌面端 | macOS 桌面端 | Linux 桌面端 | 手机 / 网页 PWA |
| :--- | :---: | :---: | :---: | :---: |
| 发送文字 / 剪贴板 | ✅ | ✅ | ✅ | ✅（含粘贴并发送、系统分享菜单） |
| 接收文字 | ✅ 自动写剪贴板（含锁屏暂存） | ✅ 自动写剪贴板（含锁屏暂存） | ✅ 自动写剪贴板 | ✅ 实时卡片 + 一键复制 |
| 发送文件（Offer → 按需推送） | ✅ 最高 200 MB | ✅ 最高 200 MB | ✅ 最高 200 MB | ✅ 最高 200 MB |
| 接收文件（手动确认后下载） | ✅ 落盘 + `Ctrl+V` 贴本体 | ✅ 落盘 + `⌘V` 贴本体 | ✅ 落盘 + `Ctrl+V` 贴本体 | ✅ 浏览器下载（>50 MB 内存提醒） |
| 系统托盘与桌面通知 | ✅ 原生 Win32 托盘 | ✅ 原生 AppKit 菜单栏 + 通知中心 | ✅ 纯 Go DBus 托盘 | —（支持添加到主屏幕） |
| 下载文件安全隔离 | ✅ NTFS `:Zone.Identifier` | ✅ `com.apple.quarantine` xattr | — | — |
| 离线文本暂存队列 | — | — | — | ✅ IndexedDB 加密暂存 |

---

## 传输机制

文件传输采用**零中继存储的实时两阶段握手**，避免大文件在多台电脑上无差别自动落盘：

```mermaid
sequenceDiagram
    participant S as 发送端 (PC / 手机)
    participant R as Cloudflare Relay (零存储)
    participant A as 接收端 A (如 Linux)
    participant B as 接收端 B (如 Windows)

    S->>R: 1. 加密 file-offer (文件名 / 大小 / 5分钟有效)
    R-->>A: 推送待接收卡片 + 系统通知
    R-->>B: 推送待接收卡片 + 系统通知
    Note over A,B: 未点击「接收」前不传输任何文件分片
    A->>R: 2. 用户点击「接收」→ 发送 file-accept (定向发送端)
    R-->>S: 转发 file-accept
    S->>R: 3. 加密 file-meta + 二进制 file-chunk (定向 A)
    R-->>A: 实时转发分片 → 校验 SHA-256 → 落盘并写入剪贴板
    Note over B: B 未受影响；有效期内若需要也可独立点击「接收」
```

> **边界规则**：5 分钟到期后仅拒绝新的接收请求，已开始的传输会继续跑完；发送端主动点击「取消」或断线时，所有端卡片立即失效并中止进行中的传输。

---

## 快速开始

### 第 1 步：部署中继服务（Cloudflare Workers，免费额度即可）

> 使用被 `.gitignore` 忽略的 `wrangler.local.toml` 隔离你的自定义域名和私密配置。

```powershell
cd relay/worker
npm install
npx wrangler login

# 复制模板为本地私有配置（不会被提交到 Git）
Copy-Item wrangler.toml wrangler.local.toml
# 如需自定义域名，可在 wrangler.local.toml 中配置 routes

# 部署中继 Worker（同时托管手机端 PWA 静态页面）
npm run deploy:local
```

### 第 2 步：启动桌面客户端（Windows / macOS / Linux）

前往 [Releases](https://github.com/aliveyang/clipdrop/releases) 或 GitHub Actions 产物下载对应平台安装包：

- **Windows**：双击 `clipdrop-windows-amd64.exe`（或 ARM64 设备的 `clipdrop-windows-arm64.exe`）即可运行（无黑框，常驻托盘）。
- **macOS**：按芯片下载对应分包（Apple Silicon 选 `ClipDrop-macos-arm64.dmg`，Intel 选 `ClipDrop-macos-amd64.dmg`），将 `ClipDrop.app` 拖入 `Applications` 后启动（静默驻留顶部菜单栏，无 Dock 图标）。
  > 未经过 Apple 公证（ad-hoc 签名）的版本首次运行如遇“无法验证开发者/已损坏”提示，可执行一次：
  > ```bash
  > xattr -dr com.apple.quarantine /Applications/ClipDrop.app
  > ```
- **Linux**：按架构下载 `clipdrop-linux-amd64` 或 `clipdrop-linux-arm64`：
  ```bash
  chmod +x clipdrop-linux-amd64
  ./clipdrop-linux-amd64
  ```

<details>
<summary>Linux 剪贴板依赖说明（点击展开）</summary>

- **Wayland**：需安装 `wl-clipboard`（提供 `wl-copy` / `wl-paste`）。
- **X11**：需安装 `xclip` 或 `xsel`。
- 托盘图标基于纯 Go DBus（StatusNotifierItem + DBusMenu），兼容 GNOME（需 AppIndicator 扩展）与 KDE，无需 GTK。

</details>

### 第 3 步：配对设备

首次启动会自动打开控制面板：

1. 在 **「设置」** 填入你的中继地址（例如 `https://your-worker.workers.dev`）并保存设置。
2. 切到 **「设备」**：
   - **绑定手机**：用手机相机或浏览器扫描二维码，自动完成绑定（支持「添加到主屏幕」作为独立应用使用）。
   - **多电脑互联（Windows / macOS / Linux）**：展开 **「与其他电脑互联」**，在一台电脑点击 **「生成本机邀请码」**，粘贴到另一台电脑输入框并点击 **「加入」** 即可互通。

<details>
<summary>日常托盘操作 & CLI 进阶参数（点击展开）</summary>

**托盘菜单**：
- 左键托盘图标：打开独立控制面板（一体化发送框支持 `Ctrl+Enter` / `⌘↩` 发文字、直接拖入或粘贴文件、一键发剪贴板，顶栏快捷切换免打扰与打开接收目录）。
- 右键托盘图标：打开面板 / 一键发送当前剪贴板 / 打开接收目录 / 免打扰 / 开机自启 / 退出。

**命令行参数**（支持无头服务器与自动化脚本）：

```text
--headless          无 GUI/托盘/本地 WebUI 模式运行
--silent            静默启动进系统托盘，不自动弹出小窗
--relay-url <url>   覆盖中继服务地址（亦支持环境变量 CLIPDROP_RELAY）
--save-dir <dir>    覆盖文件默认接收目录
--device-name <n>   覆盖本机显示名称
--config <path>     指定自定义 config.json 路径
--no-clipboard      禁用真实剪贴板写入（安全测试模式）
--print-qr          打印一次手机配对链接后退出
--revoke            在中继端吊销当前房间后退出
--version           显示版本号
```

</details>

---

## 安全模型

ClipDrop 采用**零知识加密 + 最小权限凭证隔离**设计：

| 凭证 | 持有端 | 服务端存储 | 权限范围 |
| :--- | :--- | :--- | :--- |
| **房间主密钥 `K`**（256-bit） | 桌面端 & 手机 PWA | **永不上传** | 全链路 `AES-256-GCM` 端到端加解密与 AAD 认证 |
| **`pcAuthToken`** | 仅桌面端（含电脑邀请码） | `SHA-256` 哈希 | 注册房间、桌面端 `/ws/pc` 接入、吊销房间 `/api/room/revoke` |
| **`pwaAuthToken`** | 桌面端 & 手机 PWA（二维码 `#` 片段） | `SHA-256` 哈希 | 仅限 `/ws/pwa` 接入（经 `Sec-WebSocket-Protocol` 校验），**无权吊销房间** |

- **零落盘中继**：Durable Object 仅在内存中转发 WebSocket 帧与 ACK，不缓存任何消息或文件；设备离线直接返回 `409 DEVICE_OFFLINE`。
- **防未授权写盘**：接收端仅接受用户已点击「接收」的 `fileId`，任何未经确认的 `file-meta` / `file-chunk` 一律拒收（`NOT_ACCEPTED`）。
- **防本地跨站与文件投毒**：桌面内嵌 WebUI 仅监听 `127.0.0.1` 随机端口并校验 `Host`/`Origin`/`HttpOnly; SameSite=Strict` Cookie；落地文件执行跨平台文件名清洗，并写入 Windows NTFS Mark-of-the-Web（`:Zone.Identifier`）与 macOS `com.apple.quarantine` 隔离属性。
- **不可导出密钥**：手机 PWA 以 `extractable: false` 将 `CryptoKey` 持久化至 IndexedDB，降低 XSS 窃取风险。

---

## 开发与构建

<details>
<summary>从源码编译（支持预置默认中继地址）与运行测试套件</summary>

### 构建单文件二进制

```powershell
# Windows（默认生成 dist/clipdrop-windows-amd64.exe，支持 -Arch amd64 / arm64）
pwsh -NoProfile -ExecutionPolicy Bypass -File scripts\build-windows.ps1
# 可选：指定架构与预置默认中继地址
pwsh -NoProfile -ExecutionPolicy Bypass -File scripts\build-windows.ps1 -Arch arm64 -RelayURL "https://your-worker.workers.dev"
```

```bash
# Linux（纯 Go 零 CGO，支持跨平台编译与 ARCH=amd64 / arm64 分包）
bash scripts/build-linux.sh
# 可选：指定架构与预置默认中继地址
ARCH=arm64 RELAY_URL="https://your-worker.workers.dev" bash scripts/build-linux.sh
```

```bash
# macOS（需在 macOS 或 GitHub Actions macos-latest runner 上构建，支持 ARCH=arm64 / amd64 / universal）
ARCH=arm64 bash scripts/build-macos.sh
ARCH=amd64 bash scripts/build-macos.sh
```

### 运行测试

```powershell
# 1. 跨端加解密与文件名清洗向量（Node Web Crypto + Go stdlib）
pwsh -NoProfile -ExecutionPolicy Bypass -File scripts\verify-vectors.ps1

# 2. Relay Durable Object 单元测试（含 PWA 鉴权、文件握手与防回环）
cd relay\worker; npm test

# 3. Go 桌面端单元测试（两阶段握手、传输安全上限、WebUI 鉴权等）
cd desktop; go test -v ./...

# 4. 手机 PWA 传输状态机与重放防护单元测试
node scripts/test-pwa-fsm.mjs
```

</details>

更多架构设计见 [设计说明书](docs/跨端快投-设计说明书.md) 与 [实施计划方案](docs/实施计划方案.md)。
