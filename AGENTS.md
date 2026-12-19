# AGENTS.md — 给 AI / 协作者的仓库规则

本文件面向所有在本仓库工作的 AI 助手（Cursor、Claude、豆包、Copilot 等）与人类协作者。
进入仓库先读这里，再读相关 `docs/` 文档。

## 1. 提交规范（强制）

- **改完必须提交**，不允许留下未提交的工作区；多设备同步依赖这条。
- 提交信息格式：`英文类型前缀: 中文说明`，冒号后全部中文。
- 允许的前缀仅七个：`add`、`fix`、`update`、`refactor`、`docs`、`test`、`review`。
- 说明要写清**改了什么、为什么**，不要写「更新代码」这类空话。
- 示例：

```text
add: 控制通道增加 gRPC 传输，默认使用 gRPC、WS 兜底
fix: 修复 Safari 下卡片与线段不显示
docs: 补充控制通道与前端推送设计说明
```

## 2. 构建与自检（提交前全部跑过）

```powershell
$env:GOPROXY = "https://goproxy.cn,direct"   # 国内网络必需
go build ./...
go vet ./src/core/ ./src/agent/ ./src/master/... ./src/update/
go test ./src/...                            # 含 src/test/format_test.go 的 TestFormatting
cd src\web
.\node_modules\.bin\tsc.cmd --noEmit -p tsconfig.json
.\node_modules\.bin\vite.cmd build            # 产物写入 src/master/ui/dist，需与源码一起提交
```

- 新增 `.go` 文件必须 gofmt；`TestFormatting` 是唯一判断标准（仓库 checkout 是 CRLF，`gofmt -l` 会误报全仓）。
- 前端产物 `src/master/ui/dist` **入库**：构建后旧 hash 文件被删除、新文件出现，必须一并提交，否则 CI 与页面不一致。
- 版本号在 `.github/build/version.txt`（无结尾换行，写回用 `[System.IO.File]::WriteAllText`）；该文件变更的 push 会触发发版。
- 已知与本仓库改动无关的历史问题：`GOOS=darwin` 编译失败（`src/main.go` 的 `versionText`/`platformMain`）；`src/test/wireguard/conn` 并行全量跑偶发超时，单独重跑可过。

## 3. 界面规范（强制）

`src/web/src/**` 的任何改动，**完全参考 Apple macOS 设计语言**：

- 规范正文：`docs/ui-design.md`
- Cursor 规则：`.cursor/rules/ui-design.mdc`（栅格 4pt、字体 13/400、圆角 6/10/12、双层阴影、只有标题栏可拖、8px 边框缩放、只动画 `transform`/`opacity`、尊重 `prefers-reduced-motion`）
- 持久化一律走 `core/ScopedStorage.ts` 的 `(浏览器独立标识[, origin])` 命名空间（标识是 localStorage 里的随机 `lasitan_browser_id`，指纹只做记录），禁止直接写 `localStorage` 裸键

## 4. 架构速查

| 主题 | 文档 / 代码 |
| --- | --- |
| 卡片 ↔ 母卡控制通道（gRPC 默认 / WS / HTTP 兜底）、前端 WS 推送 | `docs/transport.md` |
| Web 一键升级、WS 回送状态、母卡代下安装包 | `docs/upgrade.md` |
| nginx 与 ACME 证书 | `docs/nginx.md` |
| UI 设计语言 | `docs/ui-design.md` |
| UI 性能函数级方案 | `docs/ui-performance.md` |
| 帧协议 | `src/core/wire/`（`wire.go` 帧头、`messages.go` 消息、`ui.go` UI 消息） |
| gRPC 传输 | `src/core/grpclink/` + `src/master/hub/link.go` + `src/agent/link.go` |

## 5. 约定

- 除用户特别指定，所有任务在约定的那台机器上完成，不擅自换机、不擅自 push。
- 用户要求「测试完全成功再推送」时，必须全量通过后再 push，失败就先修。
- 拓扑/网络组的窗口式交互（标题栏拖动、边框缩放）是已验收特性，改动时不要回退。