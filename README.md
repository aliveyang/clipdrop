# 跨端快投（ClipDrop）

极轻零 CGO 单文件桌面端（Windows / Linux）+ 零安装扫码 PWA + 零知识端到端加密（`AES-256-GCM`）的跨网快投工具。  
支持 **手机 → 电脑** 语音/文字/文件直投，以及 **Windows ↔ Linux 电脑双向互联**。

---

## 核心特性

- **开箱即用，零命令行门槛**：
  - **Windows**（约 `7.5 MB`，纯 Go 零 CGO）：双击无黑框运行、单实例防多开、原生系统托盘与轻气泡提示、免管理员一键开机自启。
  - **Linux**（约 `9.0 MB`，纯 Go 零 CGO）：纯 Go DBus 系统托盘（StatusNotifierItem + DBusMenu）与桌面通知，**无需安装 GTK / WebKit 依赖**，兼容 GNOME / KDE / Wayland / X11。
  - **统一内嵌控制面板**：点击托盘图标以无地址栏独立小窗（Chromium/Edge `--app` 模式）打开，提供文字快投、一键发剪贴板、文件拖拽发送、手机扫码、电脑互联、历史记录与设置。
- **收到即 `Ctrl+V`**：
  - 文字直接写入系统剪贴板（UTF-8 无损，Windows 自动处理 CRLF 与锁屏暂存）。
  - 图片/文件自动落盘至 `~/Downloads/ClipRelay/`，并默认以**文件本体**写入剪贴板（Windows `CF_HDROP` / Linux `text/uri-list`），在微信、飞书、资源管理器、浏览器上传框中直接 `Ctrl+V` 即可粘贴文件，也可一键切换为“仅复制文件路径”。
- **Windows ↔ Linux ↔ 手机全端互联**：
  - 同房间多台电脑互发文字与文件，中继自动排除发送方避免回环，并支持定向投递给指定设备。
  - 手机端零安装扫码即开 PWA，支持“粘贴并发送”、Android 系统分享菜单直投（Web Share Target）与加密离线暂存队列。
- **零知识端到端加密（E2EE）**：
  - 256-bit 房间主密钥 `K` 仅存于配对 URL 的 `#<K>` 锚点中，永不发送到服务端。
  - 全链路 `AES-256-GCM` + 规范 AAD 认证 + 防重放窗口 + Windows NTFS Mark-of-the-Web（`:Zone.Identifier`）+ 文件名安全清洗。

---

## 快速上手

### 1. 部署你自己的中继服务（Cloudflare Workers，免费额度足够日常使用）

为了保持仓库干净与个人配置隔离，请使用被 `.gitignore` 忽略的 `wrangler.local.toml` 存放你的自定义域名或私密配置：

```powershell
cd relay/worker
npm install
npx wrangler login

# 复制模板为本地私有配置（已被 .gitignore 忽略，不会提交到 Git）
Copy-Item wrangler.toml wrangler.local.toml
# 如需绑定自定义域名，可在 wrangler.local.toml 中添加 routes 配置

# 使用本地私有配置部署
npm run deploy:local
```

### 2. 启动桌面客户端（Windows / Linux）

从 [Releases](https://github.com/aliveyang/clipdrop/releases) 下载对应平台的单文件二进制：

- **Windows**：双击 `clipdrop-windows-amd64.exe`。
- **Linux**：赋予执行权限后运行：
  ```bash
  chmod +x clipdrop-linux-amd64
  ./clipdrop-linux-amd64
  ```
  > Linux 剪贴板依赖系统工具：Wayland 请安装 `wl-clipboard`（`wl-copy` / `wl-paste`），X11 请安装 `xclip` 或 `xsel`。

首次启动会自动弹出独立小窗：
1. 在 **「历史与设置」** 中填入你的 Workers 中继地址（例如 `https://your-worker.workers.dev`）并保存。
2. 切到 **「配对与设备」**：
   - **绑定手机**：用手机相机或浏览器扫描二维码，打开网页即可投递（可「添加到主屏幕」作为独立 PWA 使用）。
   - **Windows ↔ Linux 电脑互联**：在第一台电脑点击 **「生成本机邀请码」**，复制到另一台电脑的 **「加入房间」** 输入框中提交，两台电脑即可进入同一加密房间互发剪贴板和文件。

> **安全提醒**：手机扫码链接不包含电脑端鉴权凭证（`pcAuthToken`），只能发送；而“电脑邀请码”（`clipdrop-pc://...`）包含完整房间凭据，请**仅用于绑定你自己的其他电脑，切勿分享给他人**。

### 3. 日常使用与托盘菜单

- **左键点击托盘图标**：打开独立小窗（支持拖拽文件、`Ctrl+Enter` 发文字、查看历史与在线设备）。
- **右键点击托盘图标**：
  - `打开跨端快投`
  - `发送当前剪贴板`（不打开窗口，直接把本机剪贴板文字发给其他在线电脑）
  - `打开接收文件夹`
  - `暂停接收（免打扰）`
  - `开机自动启动`
  - `退出`

### 4. 进阶命令行参数（可选）

桌面端同时保留完整 CLI 模式，适合无头服务器、脚本集成或自动化测试：

```text
--headless          无 GUI/托盘/本地 WebUI 模式运行
--silent            静默启动进系统托盘，不自动弹出小窗（开机自启默认使用）
--relay-url <url>   覆盖中继服务地址（也可通过环境变量 CLIPDROP_RELAY 指定）
--save-dir <dir>    覆盖文件默认接收目录
--device-name <n>   覆盖本机显示名称
--config <path>     指定自定义 config.json 路径
--no-clipboard      禁用真实剪贴板写入（安全测试模式）
--print-qr          打印一次手机配对链接后退出
--revoke            在中继端吊销当前房间后退出
--version           显示版本号
```

---

## 从源码构建与验证

### 本地构建单文件二进制（纯 Go 零 CGO）

可在构建时通过 `-RelayURL`（Windows）或 `RELAY_URL`（Linux）预置默认中继地址，实现真正的双击免配置分发：

```powershell
# Windows（生成 dist/clipdrop-windows-amd64.exe，无黑框 GUI 模式）
pwsh -NoProfile -ExecutionPolicy Bypass -File scripts\build-windows.ps1
# 或注入默认中继地址：
pwsh -NoProfile -ExecutionPolicy Bypass -File scripts\build-windows.ps1 -RelayURL "https://your-worker.workers.dev"
```

```bash
# Linux（纯 Go 零 CGO，可在任意系统交叉编译，无需 GTK 依赖）
bash scripts/build-linux.sh
# 或注入默认中继地址：
RELAY_URL="https://your-worker.workers.dev" bash scripts/build-linux.sh
```

### 运行测试套件

```powershell
# 1. M0 跨端加密与文件名清洗共享向量（Node Web Crypto + Go stdlib）
pwsh -NoProfile -ExecutionPolicy Bypass -File scripts\verify-vectors.ps1

# 2. M1 中继 Durable Object 单元测试（含双向防回环与 CORS 白名单）
node --test relay/worker/test/room-do.test.mjs

# 3. Go 桌面端单元测试（WS 分片帧、传输安全上限、WebUI 鉴权与邀请码互绑）
cd desktop && go test -v ./...

# 4. 本地端到端联调（使用 --no-clipboard，不污染真实剪贴板）
node scripts/test-e2e.mjs
```

---

## 安全与隐私说明

- **零知识中继**：中继服务端仅存储 `SHA-256(pcAuthToken)` 用于鉴权，不落盘、不缓存任何明文或密文消息；设备离线时直接返回 `409 DEVICE_OFFLINE`。
- **本地控制面板隔离**：桌面内嵌 WebUI 仅监听 `127.0.0.1` 随机端口，强制校验 `Host`、`Origin` 与 `HttpOnly; SameSite=Strict` 会话 Cookie，防范跨站请求与 DNS Rebinding。
- **密钥隔离**：手机端 PWA 将房间密钥以不可导出 `CryptoKey`（`extractable: false`）持久化至 IndexedDB，离线队列文本亦经该密钥加密存储。

更多架构细节见 [docs/跨端快投-设计说明书.md](docs/跨端快投-设计说明书.md) 与 [docs/实施计划方案.md](docs/实施计划方案.md)。
