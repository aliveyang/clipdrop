# 跨端快投（ClipDrop / ClipRelay）

极轻单文件电脑端 + 零安装扫码 PWA + 零知识端到端加密（`AES-256-GCM`）的跨网直投工具。  
设计基线见 [docs/跨端快投-设计说明书.md](docs/跨端快投-设计说明书.md) 与 [docs/实施计划方案.md](docs/实施计划方案.md)（`v1.2-draft`）。

## 当前状态（Phase 1 初步完成：M0–M4）

| 里程碑 | 目录 | 状态与实测 |
| --- | --- | --- |
| **M0** 协议契约与共享向量 | `protocol/`, `scripts/verify-vectors.*` | Node.js Web Crypto API **30/30** + Go stdlib **3/3 PASS** |
| **M1** 单一中继（Cloudflare Workers + DO Hibernation） | `relay/worker/` | `npm test` **2/2 PASS**（注册、403 越权拦截、Hibernation attachment、二进制分块、ACK 超时、吊销） |
| **M2** 零依赖手机 PWA | `pwa/` | 语法校验 + `crypto.js` 非导出 `CryptoKey` / M0 向量校验 **PASS** |
| **M3** Go 桌面客户端（`relay_only`） | `desktop/` | `dist/clipdrop-windows-amd64.exe` **`6.47 MB`**（远低于 `<= 15 MB` 预算，纯 Go 零 CGO） |
| **M4** 本地端到端联调 | `scripts/test-e2e.mjs` | 真实 Go 二进制 + PWA `crypto.js` 全链路 **PASS**（403 鉴权、文本送达、乱序 3 块文件重组 + `_con.txt` 清洗 + `:Zone.Identifier`） |

## 快速本地验证

```powershell
# 1. M0 共享向量校验（Node Web Crypto + Go stdlib）
pwsh -NoProfile -ExecutionPolicy Bypass -File scripts\verify-vectors.ps1

# 2. M1 中继单元测试
node --test relay/worker/test/room-do.test.mjs

# 3. 编译 Windows 桌面端（纯 Go 零 CGO，约 6.5 MB）
pwsh -NoProfile -ExecutionPolicy Bypass -File scripts\build-windows.ps1

# 4. M4 本地端到端联调（使用 --no-clipboard，不污染真实剪贴板）
node scripts/test-e2e.mjs
```

> Linux 构建请在 WSL2 / Docker / Linux CI 中运行 `scripts/build-linux.sh`（后续接入 GUI 托盘需安装 `libgtk-3-dev` 与 `libayatana-appindicator3-dev`）。

## 部署到 Cloudflare Workers（就绪后手动执行）

```powershell
cd D:\code\github\clipdrop\relay\worker
npx wrangler login
npx wrangler deploy
```

部署完成后，将电脑端指向你的 Worker URL 运行：

```powershell
.\dist\clipdrop-windows-amd64.exe --relay-url https://<your-worker>.workers.dev --print-qr
```
