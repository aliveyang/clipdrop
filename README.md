# 跨端快投 (ClipDrop / ClipRelay)

电脑装一个几 MB 的极轻托盘客户端，手机不装任何 App 扫码即开网页/PWA，跨任意网络免配置——语音/文字直达电脑系统剪贴板，图片/文件安全落盘并自动复制路径或图片本身。

## 核心特性

- **零装 App**：手机扫码即开纯原生 PWA（`< 30 KiB`），支持「添加到主屏幕」与大号语音输入框。
- **跨网免配置**：电脑端主动出站建立 `WSS` 长连接，穿透家用宽带 NAT、代理与热点，无需公网 IP。
- **零知识 E2EE**：端到端 `AES-256-GCM` 加密，256-bit 主密钥仅置于 URL `#fragment`（永不发往服务端）；中继纯内存转发、不落盘。
- **多平台轻量客户端**：MVP 采用 Go 单文件二进制（Win/Linux Wayland 优先），常驻托盘、支持多台电脑同房间广播。

## 文档索引

- [产品与技术设计说明书](./docs/跨端快投-设计说明书.md)（v1.0-draft）
- [实施计划方案](./docs/实施计划方案.md)（M0–M4 里程碑、验收标准、风险清单与联调指南）

## 规划目录结构

```text
clipdrop/
├── README.md
├── docs/
│   ├── 跨端快投-设计说明书.md
│   └── 实施计划方案.md
├── protocol/          # 协议 JSON Schema、错误码定义与跨语言共享测试向量
├── relay/             # 极简零知识中继（Cloudflare Workers + Durable Objects 为主，Go 单文件为备）
├── pwa/               # 手机端零框架 PWA（原生 HTML/CSS/JS + Web Crypto + SW + 图标）
├── desktop/           # 电脑端 Go 轻量托盘客户端（Win32/Wayland 剪贴板、安全落盘、二维码）
└── scripts/           # 构建、打包、测试向量校验与本地联调脚本
```

## 当前状态

- 已完成架构设计与实施计划梳理（**规划阶段，尚未初始化 Git 或编写业务代码**）。
- 现行生产过渡服务 `clip-relay`（联想 Ubuntu + 机革 Windows）保持原样运行，不在此阶段改动。
