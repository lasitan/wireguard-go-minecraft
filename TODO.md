# TODO

## 历史

- [x] 将所有 test 归到文件夹内（已完成：`src/test/**` 已镜像 `src` 包结构）

---

## 设计规范（已完成 2026-12-16）

界面改造的强制标准：**完全参考 Apple macOS 设计语言**。

- 规范正文：`docs/ui-design.md`（栅格、字体、颜色材质、圆角阴影、动效、窗口式交互、Safari 渲染约束、提交前自查清单）
- Cursor 规则：`.cursor/rules/ui-design.mdc`（`src/web/src/**` 生效，写 UI 代码前必读）
- 要点：4pt 栅格；正文 13/400/18、标题 13/590/18、辅助 11；圆角 6/10/12；双层阴影；直接操作 0ms 跟手；只有标题栏可拖、边框 8px / 角 14px 缩放；`backdrop-filter` 不压实时层；常驻内容禁用 `foreignObject`；SVG 表现属性不加 `transition`。

---

## UI 待办（作用域 `src/web/src`）

### ✅ 1. 网络组改用「标题栏」拖动（已完成 2026-12-16）

- `pages/topology/SubnetZones.tsx` 重写：`<g class="subnet-zone">` 不再接 pointer，改由 `.subnet-zone-bar`（28px 标题栏，SVG `text` 标题 + 右对齐 prefix）承载拖动；区域主体 `pointer-events: none`，拖空白仍是平移画布
- `pages/topology/useSubnetZoneDrag.ts`：整组节点同 delta 的逻辑不变，新增拖动时 `translateZoneRect()` 让自定义窗口跟着走，松手 `flushZoneRects()`
- `pages/topology/topology.css`：`.subnet-zone` 改 `pointer-events: none`，新增 `.subnet-zone-bar / -bar-bg / -title`，光标 `move`

### ✅ 2. 网络组支持边框缩放（已完成 2026-12-16）

- 新增 `topology/ZoneLayoutStore.ts`：按 `(指纹, origin)` 存每个子网的 `{x,y,w,h}`，最小 240×160，280ms 防抖落盘
- `topology/SubnetGroups.ts`：`subnetZones()` 改为「人工矩形 ∪ 节点包围盒」——缩放不裁卡片，加节点也不冲掉用户尺寸；顺带 `pruneZoneRects()` 清理已消失的子网
- 新增 `pages/topology/useSubnetZoneResize.ts`：4 边 + 4 角，1:1 跟手，触底时锚定对边不变形
- `pages/topology/SubnetZones.tsx`：8 个透明命中区 + 对应 cursor；双击手柄或标题栏空白处还原为「贴合内容」
- `pages/topology/topology.css`：`.subnet-zone-handle` 与 4 种缩放光标

### ✅ 3. 控件位置按浏览器指纹隔离（已完成 2026-12-16）

- 新增 `core/BrowserFingerprint.ts`：UA + platform + language + timezone + screen + DPR + Canvas 哈希 + WebGL renderer + 持久化 salt → 16 位 id
- 新增 `core/ScopedStorage.ts`：`scopedKey(base, {origin})` 统一命名空间、`readJson/writeJson/removeKey`、`migrateLegacyKey` 一次性搬迁旧裸键
- 已接入：`topology/NodePositionStore.ts`、`topology/SubnetLabelStore.ts`、`pages/topology/SettingsDrawer.tsx`、`topology/ZoneLayoutStore.ts`
- 限制：指纹可伪造、会漂移；跨设备恢复仍需 `(账号, 指纹)` 双键

### 4. 界面卡顿（性能）— 方案已写，待实现

> 函数级实现说明见 `docs/ui-performance.md`（度量基准、P-01…P-13 逐项改造、路由重写、C/WASM 边界、里程碑 M1–M5、验收与陷阱）。以下为摘要。

**热点**（1-3 改完后依然成立）
1. `pages/topology/TopologyPage.tsx:41-49` 每次 `notify()` 全量重跑 `syncPlacedNodes` / `ResolveIpConflicts` / `BuildEdgeGraph` / `subnetZones`，并重建整棵 SVG
2. `state` 是整体可变对象，`AppRoot` 整树刷新 → 子组件拿不到稳定 props，memo 全失效
3. `pages/topology/AgentNodes.tsx:76` 每节点一个 `foreignObject`，每帧光栅化
4. `bottomDock.css:27`、`nginxTreePanel.css:16` 的 `backdrop-filter` 压在实时重绘层上
5. `pages/topology/MeshEdges.tsx` 每条边一个 `<path>` + `stroke-dasharray` 动画
6. `topology/PositionTween.ts` 每帧对全部节点插值
7. `topology/PcbRouter.ts` + `pcbRoute.worker.ts`：是否按连通块增量重算待确认

**顺序**：分层 memo → 拖拽期降级为纯 SVG → 视口裁剪（>80 节点）→ 边增量 diff → 派生值按 revision 缓存 → 只动画 `transform` / `opacity`

**C/WASM 边界**：值得的只有 `PcbRouter` 寻路、大规模布局、RTT 排序；DOM/SVG 渲染与事件分发不适合。先做完上面几条，多数卡顿来自重复渲染，直接上 WASM 常常只优化了 10% 的耗时。

### ✅ 5. 修复 Safari 下卡片与线段不显示（已完成 2026-12-16）

**现象**：Chrome 正常，Safari（macOS / iOS）Agent 卡片与连线不可见。

**根因（三处叠加）**
1. `AgentNodes.tsx` 卡片用常驻 `foreignObject`，挂在 `<g transform>` 内又被外层 viewBox 缩放，Safari 会整块不绘制；`width/height: 100%` 在非 1 缩放比下还可能算成 0
2. `TopologyPage.tsx` 全屏 `<pattern id="cam-grid">` 里带 `vectorEffect="non-scaling-stroke"`，Safari 的 pattern 已知缺陷会连带整层失效
3. `MeshEdges` 的 `stroke` 走 CSS 变量并带 `transition: stroke`，Safari 可能停留在初始值 `none`，于是所有线透明

**处理**
- 卡片改为纯 SVG：`rect` 底/选中环 + `text`（名称/斜体/标签/徽标）+ 状态圆点，`fitText()` 手动截断；只有双击重命名时才挂一个临时 `foreignObject` 输入框。顺带消掉性能热点 3
- 网格底改为纯色 `rect` + `.stage` 背景，删除 `pattern` 与 `vectorEffect`
- `stroke / strokeWidth / strokeDasharray` 全部写成 `<path>` 属性，CSS 只保留动画与透明度，不再有 `transition: stroke`

**验收**：Safari 17/18 双端、`prefers-reduced-motion` 开与关、50%/150% 缩放、节点 > 30 —— 尚未在真机 Safari 实测，仅通过 `tsc` + `vite build` + `go build ./...` 验证。

---

## 升级流程（2026-12-17，v2.17.0 起）

### ✅ 更新包改下到 /tmp，装完即删

- 新增 `update.DownloadDir()`：统一 `/tmp/lasitan-cluster-update`（unix 硬编码 `/tmp` 且不看 `TMPDIR`；windows 用 `%TEMP%`）。旧行为是 `filepath.Dir(exe)`，root 手工部署时就是 `/root`
- 新增 `update.InstallBinary()`：`/tmp` 常与安装目录不同文件系统，`rename` 不能跨设备，所以先复制到 `exe.new` 再同目录原子替换
- deb 分支：`dpkg -i` 返回后立即删除安装包并打印路径；二进制分支：替换后删除下载的临时文件
- 新增 `update.CleanupDownloads()`：启动时清理下载目录里 10 分钟以上的残留。阈值是为了避免 `dpkg` 触发服务重启的瞬间误删它正在读取的包

### ✅ 本版一次性：清除 /root 遗留更新包（已完成，2.18.0 移除）

- `src/update/legacy_root.go` 扫 `/root`，只删 `.lasitan-update-*`、`lasitan-cluster_*.deb`、`lasitan-cluster-*.deb`、`lasitan-cluster-linux-*` / `-windows10-*`、`lasitan-cluster.new` / `.old`；已安装的 `lasitan-cluster` 本体不在匹配范围内
- **2.18.0 已按要求删除整个 `legacy_root.go`，并去掉 `src/main.go` 里的 `update.CleanupLegacyRoot()` 调用**；此后不再触碰 `/root`

---

## Nginx 证书（2026-12-18，v2.18.0）

### ✅ 证书库接入内置 ACME，只允许下载与删除

- 移除 `POST /api/nginx/certs` 与前端粘贴框：证书只能由卡片上报，管理界面只有「下载（zip：fullchain + privkey + README）」和「删除」
- 新增 `agent/acme.go`：卡片自己下单 HTTP-01 并续期，证书落在 `/etc/lasitan/nginx/certs/acme/<域名>.crt|.key`，账号密钥在 `/var/lib/lasitan-acme/account.key`
- 校验通道：`/etc/lasitan/nginx/acme` webroot + 开 ACME 时的 `:80 default_server` 兜底，站点块内也插 `/.well-known/acme-challenge/`；首次签发若 nginx 未起则临时占用 `:80`
- `NginxStatus.certs[]` 把本机证书上报给 Master，`store.UpsertACMECert` 按「卡片 + 主域名」去重入库（续期原地更新，不堆行）
- 失败降级：签发失败且本地无证书时写 7 天自签证书保证 `nginx -t` 能过，错误显示在面板与状态里，不影响隧道
- Master 配置新增 `acme{enabled,email,directoryUrl,renewBeforeDays}`（`deploy/examples/lasitan-cluster-master.json.example` 已补）

### ✅ Nginx 支持所有卡片（不再限母卡）

- 去掉 `store.PutNodeNginx` 的母卡校验与 `api.nginxView` 的 `IsMagnetParent()` 过滤；`nginxNodeView` 新增 `mother` 标记，面板文案从「母卡」改为「卡片」，树杈里区分母卡/子卡
- 顺手修掉 `server_name` 多域名（空格分隔）被校验拒绝、与 UI 提示不一致的问题（`ValidateServerName`，最多 20 个名字）

---

## 控制通道（2026-12-18，v2.19.0）

### ✅ 卡片 ↔ 母卡增加 gRPC，默认使用 gRPC

- 新增 `src/core/grpclink`：手写 `grpc.ServiceDesc`（`lasitan.cluster.Link/Channel` 双向流），
  载荷复用既有 `wire.EncodeFrame` 帧，**不引入 protoc / codegen**；消息体是 `wrapperspb.BytesValue`
- 端口复用：母卡 `api.grpcMux` 判断 `ProtoMajor==2 && Content-Type: application/grpc`，
  明文用 `h2c` 包装、TLS 用 ALPN，gRPC 与 REST/UI 共用同一个 `listen`，不需要新端口与防火墙规则
- 会话层抽离：`hub.agentLink`（`wsLink` / `grpcLink`）与 `agent.agentLink`（`wsAgentLink` / `grpcAgentLink`），
  `hub.serve` 与 `wsClient.session` 只认接口，gRPC 与 WS 走同一条代码路径
- 顺序：`ConfigLoop` 每轮 gRPC → WS → HTTP 轮询（1 分钟窗口）→ 指数退避；老母卡无该服务时自动降级 WS
- 观测：`wire.LinkGRPC = 3`，presence 帧与 `/api/nodes/stats` 的 `link` 显示 `grpc`，面板徽标/概览也随之更新
- 细节与验证命令见 `docs/transport.md`

### ✅ 前端流式数据改走 WS，HTTP 只作兜底

- 新增 `UITrafficSub (0x4A)` / `UITraffic (0x4B)`：浏览器订阅「节点 + 区间」，母卡订阅后立即推一次，
  之后每 15s 推（`uiTrafficEvery`，曲线最细粒度 1 分钟，无需更快）
- `pages/agentPanel/TrafficTab.tsx` 改为 `watchNodeTraffic` 推送优先，`isLive()` 为假或 demo 模式才 30s 轮询 HTTP
- 断线重连由 `UIHelloAck` 自动重放 `UISubscribe` 与 `UITrafficSub`，面板不需要自己重订
- 其余推送（mesh/meta/version/presence/nodeStats）此前已是 WS 优先，`Session.refresh` / `useNodeStats` 保留 HTTP 兜底

---

## 自升级链路（2026-12-18，v2.20.0）

### ✅ Web 内点更新能真正无缝升级

- 根因：`upgradeMaster` 调 `SpawnDetached` 时不带 release manifest，detached updater 在重启窗口里还要再访问一次 `api.github.com`；网络受限时命令直接失败，旧代码还会回「已是最新版本」把失败掩盖掉
- 现在：manifest 一定随 `--release=` 传入；母卡先把本机安装包下到缓存、复制进 `/tmp/lasitan-cluster-update`，用 `--pkg-dir=` 交给 updater；装完即删，升级过程不再依赖外网
- 拿不到版本信息时返回明确错误（带 `status.Error` + 手动升级提示），不再假成功
- 升级状态落盘 `upgrade-state.json`，重启后的新进程 `reconcile()` 比对版本即判定 `done`，浏览器收到推送后自动刷新到新 UI

### ✅ 升级回送改走 WS，HTTP 兜底

- 新帧 `TypeUIUpgrade (0x4C)`，载荷 JSON `upgradeReport`（`key/name/phase/message/from/to/atMs`）
- 状态唯一来源是母卡 `upgradeTracker`：agent ack 失败立即 `failed`，卡片带着新版本重连即 `done`，15 分钟未完成由 `sweep` 判 `failed`，完成后 10 分钟从报告里淡出
- HTTP 兜底：`/api/version` 增加 `upgrades` 字段，`isLive()` 为假时前端 4s 轮询它（复用原 GET，没有新端点）
- 前端 `UpgradeActions` 以推送为准，只在本地保留 15 分钟超时保险；母卡 `done` 后延时 1.8s 刷新

### ✅ 访问不了 GitHub 的机器由母卡代下安装包

- 新增 `src/master/updatefeed`：按资产名 single-flight 下载 + size/sha256 校验 + `http.ServeContent` 直出（支持 Range）
- 票据机制：`?t=<32 位随机>` 绑定「一个 release 的资产集合」，30 分钟有效；不携带 agent token，也不允许当通用下载代理用
- `UpdateCmd.PkgURL` 为尾部可选字段，旧卡片自动忽略，新旧混部安全
- 取包顺序：本地 `--pkg-dir` → 母卡 `--pkg-url` → GitHub（带 `ghfast.top` 代理）；前两级失败只会打日志并回落，不让升级失败
- 删除策略：全机组都取过包后 2 分钟删、无人取 20 分钟删、母卡启动 `Prune()` 清残留；卡片侧依旧是装完即删

### ✅ 多台机器同一份安装包只下一份

- `packageRelay` 智能判断：目标 ≥ 2 台，或任一目标地理在 CN（大概率访问不了 GitHub）→ 母卡代下；单机非 CN → 卡片直接走 GitHub，不占用母卡带宽
- 一个请求只发一张票据，所有目标共用；`Ensure()` 的 single-flight 保证并发请求只触发一次外网下载（有测试用源站命中计数验证）

---

## UI 文案 / 触屏 / 边流动（2026-12-18，v2.20.1）

### ✅ nginx 纳管页面只留名称，解释改成提示符号

- 面板标题随层级变：`Nginx` + `安装` / `集群` / 卡片名称；配置页标题就是卡片名，正文只留 `地址 · 端口 · 母卡/子卡` 与状态徽标
- 删除的解释句：安装页的「勾选后…」、配置页的「已安装但未运行」、「仅 80 端口时不配置证书」、自动证书说明、证书库说明、全部字段 hint 文字
- 新组件 `ui/Hint.tsx`：15px `?` 徽标，悬停展开、**点按固定**、键盘聚焦展开，Esc / 点外面 / 滚动自动收起；气泡用 portal + `position: fixed`，不会被 `overflow: auto` 的面板裁掉
- 只剩数据与状态直接显示：`离线`、`未运行`、`证书 2027-01-01 到期`、接口报错
- 规则写进 `docs/ui-design.md` §9 与 `.cursor/rules/ui-design.mdc` 第 11 条

### ✅ 所有 UI 操作支持触屏

- 新增 `styles/touch.css`：`touch-action: manipulation`（去掉双击缩放与 300ms 延迟）、`-webkit-tap-highlight-color: transparent`、`@media (hover: none)` 下让 `.edit-hint` 默认可见
- 命中区：`pointer: coarse` 下 `.icon-btn` 40×40、nginx 面板 ✕ 20→32、底栏按钮 44、复选框 20、输入框 16px（挡 iOS 聚焦放大）
- 网络组窗口：标题栏 28px 视觉 + 48px 透明拖动带（`.subnet-zone-bar-hit`，仅粗指针可交互），缩放把手 8/14 → 22/30；抽屉缩放边 8→18、角 14→26
- 触屏没有双击：标题栏**长按 450ms** 改名（`LONG_PRESS_MS`），鼠标双击照旧
- `pointercancel` / 窗口失焦 / 切标签页 / 右键菜单会清理拖拽态（新 `app/MotionWatchdog.ts`），避免手势被打断后 UI 卡在拖拽中

### ✅ 修复线段不再动态滚动

- 根因一：绿色边的流动动画整块包在 `@media (prefers-reduced-motion: no-preference)` 里，`reduce` 下还被 `animation: none !important` 打死 —— 系统关掉「动画效果」或开了「减弱动态效果」时，线段就永远静止
- 根因二：动画受 `.stage.is-moving` 的 `animation-play-state: paused` 管；该 class 来自 `draggingId / draggingZone / isTweening()`，任何一次丢失的 pointerup（手指滑出窗口、系统手势打断、切标签页）都会让它常驻，流动与 PCB 路由一起僵死
- 现在：流动动画移出媒体查询，`reduce` 下只把时长翻倍；`MotionWatchdog` 在 pointerup/cancel/blur/visibilitychange/contextmenu 后清理残留拖拽态；`isTweening()` 会丢弃超过 2×DURATION 的孤儿补间
- 实测（无头 Edge + CDP）：`animationName=edge-flow-solid`、`playState=running`、`stroke-dashoffset` 0.7s 内 24.06→15.95；模拟 `prefers-reduced-motion: reduce` 后仍为 running，时长 5.6s

---

## Nginx 接管已有实例（2026-12-18，v2.21.0）

### ✅ 装了 nginx 的机器也能点安装（原来会被端口占用打死）

- 旧行为：`probeNginx()` 说有 nginx 就跳过安装，然后拿 `/etc/lasitan/nginx` 去启动；系统服务占着 :80 时 `nginx -c` 直接失败，机器上原有站点既没被纳管也没被保住
- 现在：先 `detectForeignConfig()` 认人（`/etc/nginx`、`/usr/local/nginx/conf`、`/opt/homebrew/etc/nginx` 等），再 `systemctl/service/rc-service/init.d` 依次停服，最后按 pid 文件 SIGTERM 兜底；停不下来就报错，不装成功

### ✅ 原有配置自动同步进纳管列表

- 只收真正加载的文件：`conf.d/*.conf`、`sites-enabled/*`（symlink 解析去重）、`vhosts/*.conf`，外加主配置里内联的 `server{}`（`core.ExtractServerBlocks` 按层级提取，`stream{}` 里的 `server` 不误抓）
- `sites-available` 不收：那里是没启用的站点，导进来等于替人打开
- 复制到 `/etc/lasitan/nginx/imported/<序号>-<文件名>.conf`，字节不变，只去掉 `listen` 上的 `default_server`、丢弃发行版欢迎页（`default` + `server_name _`）
- 主配置多一行 `include /etc/lasitan/nginx/imported/*.conf;`，老站点照常对外服务，只是进程换成纳管实例
- 每次协调按源文件签名重写一次，源文件删掉则同步清掉；空 `imported` 目录不会让 `nginx -t` 报错

### ✅ 冲突不拖死整张卡片

- 接管文件和纳管站点真冲突（重名 upstream、端口、语法错误）时，`nginx -t` 失败后把 `imported/` 挪成 `imported.off` 再验一次：纳管站点照常生效，状态里给 `importError` + 每个文件的 `rejected`，而不是整卡 nginx 挂掉

### ✅ 停用后端口还给系统 nginx

- `/etc/lasitan/nginx/.adopted` 记住原配置目录；停用/移除时随目录一起改名，并 `systemctl start nginx`（或按原 conf 直接拉起），不会把机器留在「没有任何 web 服务器」的状态

### ✅ 界面

- 安装列表里已纳管的卡片也能再勾（= 重新下发 + 重新同步原有配置），带 `已有` 徽标（`status.foreignFrom`）时说明会接管
- 卡片配置页在「网站列表」下多一段只读「原有配置」：`server_name`、端口、目标地址、未加载原因
- 文档：`docs/nginx.md` §5.1 新增接管流程

---

## 修复升级后 Web 反复刷新（2026-12-18，v2.21.1）

### ✅ 现象

母卡自升级完成、新页面打开后控制台每约 2 秒整体刷新一次，永远停不下来。

### ✅ 根因

- `upgradeForget = 10 * time.Minute`：`done` 报告要留 10 分钟才被 `sweep()` 删掉
- `ui_ws.go` 的 `upgradeFrame()` 在**每个新连接**的首帧快照里都带上它
- 前端 `applyUpgradeReport` 判的是 `cur?.phase !== "done"`，而刷新后模块级 `state.upgrades` 是空的（`cur` 为 `undefined`）→ 陈旧 `done` 被当成「刚完成」→ 1.8s 后 `location.reload()` → 状态再清空 → 再收 `done`，闭环

### ✅ 修法

- `app/UpgradeActions.ts`：只有 `cur?.phase === "running" || "sending"` 时才认为母卡刚完成，即**只刷新本页亲眼看着跑完的那次升级**
- `reloadSoon(atMs)`：按完成时间戳用 `sessionStorage[lasitan_upgrade_reloaded]` 去重（模块状态不跨刷新、sessionStorage 跨刷新存活），同一事件最多刷一次；`try/catch` 兼容无存储的隐私模式
- `pollFallback()` 的版本比对兜底分支改走同一个去重入口
- `master/api/upgrade_state.go`：`reconcile()` 的 done 文案去掉「，页面即将刷新」（新页不会再自动刷新，原话会骗人）
- 文档：`docs/upgrade.md` §3 记下这条约束，避免以后又把「收到 done」当「刚完成」

### ✅ 验证（桩 Master + 无头 Edge 数导航次数）

- 旧产物、已有完成报告场景：14s 内 9 次导航（每 2s 一次），与线上症状一致
- 新产物、同一场景：16s 内 2 次导航（首次加载 + 播种 token 的重载），之后 0 次
- 新产物、亲历 `running → done` 场景：20s 内 3 次导航，即恰好刷新一次，且刷新后收到 `done` 不再刷

---

## 修复安装 nginx 时报 invalid server_name（2026-12-19，v2.21.2）

### ✅ 现象

点安装后报 `site sy40tfr: invalid server_name "嘿华-开发"`，卡片装不上。

### ✅ 根因

`NginxTreePanel` 的默认站点用**卡片名称**当 `server_name`（`newSite(m.name || m.address)`）。卡片名称是自由文本，这类机器名就是中文；而 `server_name` 只接受主机名字符（`^[A-Za-z0-9.*_~-]{1,253}$`），Master 的 `ValidateNginxConfig` 直接拒收，安装请求第一步就失败。新增站点也走同一条错误路径。

### ✅ 修法

- 新增 `core/serverName.ts`：`serverNames` / `badServerName`（复刻后端 `reName` 与 20 个上限）/ `seedServerName`（卡片地址去掩码去端口，`10.7.0.5/24` → `10.7.0.5`，取不出用 `_`）
- `defaultConfig` 与「添加网站」改用 `seedServerName(m.address)`，名称不再参与
- 安装前 `repairNames()`：历史遗留的非法名称按卡片地址重建，其余字段原样，安装不再被一条旧数据卡死（提示语为「已下发，站点名称按卡片地址重建」）
- 保存/停用前拦一道：站点名称非法直接报 `站点名称无效 <值>`，不必等 Master 回错；站点名称输入框下方同步显示错误

### ✅ 验证（桩 Master 按后端规则校验 server_name + 无头 Edge 真点安装）

- 卡片名 `嘿华-开发`、地址 `10.7.0.5/24`：安装请求体里 `server_name` 为 `10.7.0.5`，被接受，面板显示「已下发」
- 预置一条旧规格（`id: sy40tfr`、`name: 嘿华-开发`，即用户现场那份）：安装后名称重建为 `10.7.0.5`，`id` 与端口、路由原样保留，面板显示「已下发，站点名称按卡片地址重建」

---

## 修复安装 nginx 报 `nginx -t` 失败（2026-12-19，v2.21.3）

### ✅ 现象

纳管时报 `nginx -t: exit status 1: nginx: configuration file /etc/lasitan/nginx/nginx.conf test failed`，拿不到真正的 `[emerg]` 原因。

### ✅ 根因（两处，都让 nginx 整份拒收）

1. **ACME 兜底块落在 `http` 之外**：`renderNginxMain` 先写完 `http { ... }` 的闭合花括号，再把 `listen 80 default_server` 的 ACME 站点追加在后面。`server` 不允许出现在顶层，nginx 报 `"server" directive is not allowed here` —— 只要 ACME 开着，这份主配置就一定过不了 `nginx -t`，卡片整张装不上。
2. **同一 `location` 里 `proxy_read_timeout` 写了两遍**：`writeHTTPBlock` 写了站点级超时，WS 分支又写一遍 WS 的读写超时，nginx 报 `"proxy_read_timeout" directive is duplicate`。

另外报错链路本身也在掩埋原因：`testConfig()` 用 `lastLine()` 取最后一行，而 `nginx -t` 的最后一行恒定是 `... test failed`，唯一的 `[emerg]` 行正好被丢掉，用户只看到无信息量的 `exit status 1`。

### ✅ 修法

- `core/nginx.go`：ACME 兜底 `server` 移进 `http` 块内（缩进对齐）；`writeLocation` 先把 WS 的读写超时合并进 HTTP 超时字段再只调一次 `writeHTTPBlock`，WS 值优先，指令只写一次
- `core/nginx.go`：`ValidateNginxConfig` 新增两条前置拒绝——同一站点端口重复、同一 `match+path` 重复 `location`（nginx 同样整份拒收）
- `agent/nginx.go`：新增 `nginxReason()`，优先回传含 `[emerg]/[alert]/[error]` 的行并去掉 `nginx:` 前缀；`testConfig()`、`reloadOrStart()` 改用 `nginx -t: <真原因>`，不再是 `exit status 1`

### ✅ 验证（云主机 Ubuntu 22.04 + 真实 nginx/1.18.0）

- 修复前：`plain/auto/lib` 三例全部 `[emerg] "server" directive is not allowed here`（ACME 开启时）；关掉 ACME 后 `plain` 变成 `"proxy_read_timeout" directive is duplicate`
- 修复后：三例全部 `syntax is ok`；`plain` 只余非 root 绑 80 端口的权限告警，与配置无关
- 同一份 `http` 里放 `server` 与放外面做对照：放外面必报 `"server" directive is not allowed here`，放里面通过
- 单测：`TestRenderAcmeCatchAllInsideHTTP`（兜底块在 `http` 内且 `:80 default_server` 只出现一次）、`TestRenderWSAndHTTPTimeoutsDoNotDuplicate`（同一 `location` 内两个超时指令各一次且 WS 值胜出）、`TestValidateRejectsDuplicateListenAndLocation`、`TestNginxReason*`（三类 `nginx -t` 输出）

### 📌 约束（改生成器时必须守）

- `server` 只能在 `http {}` 内；往主配置追加站点/兜底块前，先确认没写穿 `http` 的闭合花括号
- `proxy_read_timeout` / `proxy_send_timeout` 在同一个 `location` 只能出现一次，WS 超时与 HTTP 超时是同一组指令，必须合并后写一次
- `nginx -t` 的真原因在第一行不在最后一行，解析输出不要只取 `lastLine`

---

## 修复纳管 nginx 的三类现场错误（2026-12-19，v2.21.4）

### ✅ 现象（同一次纳管，三种报错）

1. `nginx -t: [emerg] chown("/var/lib/nginx/body", 65534) failed (1: Operation not permitted) ... cloudlasitancom.conf:40`
2. `nginx -t: [emerg] host not found in upstream "lightsail_backend" in /etc/lasitan/nginx/imported/01-...conf`
3. `install: apt-get: exit status 100 (W: Problem unlinking the file /var/cache/apt/archives/partial/nginx_1.26.3...deb - PrepareFiles (13: Permission denied))`

### ✅ 根因

- **1**：接管来的站点带了 `client_body_temp_path /var/lib/nginx/body`（发行版路径）。nginx 启动时要把它 chown 给 worker 用户（Debian 上是 nobody/65534），agent 不是 root 就 `Operation not permitted`，而这类错误让整份配置被拒。
- **2**：只搬了 `server{}` 块，`proxy_pass http://lightsail_backend` 依赖的 `upstream` 块留在主配置 `http{}` 里（内联），纳管配置里没有这个名字，nginx 直接拒绝整棵树。
- **3**：agent 以非 root 运行，apt 连 `/var/cache/apt/archives` 都写不了；`nginx -t` 同理。三个错误其实是同一个前提问题：**这些操作都需要 root**。

### ✅ 修法

- 主配置显式接管 5 个 `*_temp_path` 到 `/etc/lasitan/nginx/tmp/*`，建树时先建目录；导入时 `core.StripTempPaths` 去掉接管文件里的旧临时目录
- 新增 `core.ExtractSharedBlocks`：提取 `upstream` / `map` / `geo` 块与 `log_format`、`limit_*_zone`、`*_cache_path` 指令，写进 `imported/00-shared.conf`（`00-` 前缀保证先加载），按 `core.SharedKey` 去重（site 文件里已定义的不会再搬，重名 upstream 会整份拒绝）
- 新增 `agent/nginx_priv_{unix,windows}.go`：root 直接跑，非 root 走免密 `sudo -n`，都不行报「需要 root 权限」；`ensurePrivilege()` 在协调最开始就判断
- `installNginx()` 改用特权命令（`sudo -n env DEBIAN_FRONTEND=noninteractive apt-get ...`，sudo 会剥环境变量所以要显式 `env`），输出解析用 `installReason()` 取 `E:` / `Error:` 行，权限类错误统一映射成「需要 root 权限」
- `nginx -t` / start / reload / `-s stop` 全部走特权命令
- 兜底从「整目录挪走」改成 **按文件定位**：`quarantineBadImported()` 逐个挪走再验，挪掉哪个能过就只留哪个在 `imported.off/`，其余放回

### ✅ 验证

- 云主机 Ubuntu 22.04 + 真实 nginx/1.18.0：带 `00-shared.conf` 的树 `syntax is ok`；把该文件移走后精确复现 `host not found in upstream "lightsail_backend" in .../01-cloud.conf:4`
- 单测：`TestExtractSharedBlocks` / `TestExtractSharedBlocksDirectives` / `TestStripTempPaths` / `TestRenderOwnsTempPaths` / `TestImportBringsAdoptedUpstreams` / `TestImportDoesNotDuplicateUpstreams`
- `go vet ./src/core/ ./src/agent/`、`go test ./src/...` 全绿

### 📌 约束（改生成器与导入时必须守）

- 接管文件只能被「减负」：去 `default_server`、去 `*_temp_path`、去欢迎页；其余字节不动，改配置仍在原文件里改
- 任何被站点引用的 http 级名字（upstream / map / geo / log_format / zone / cache_path）都要搬进 `00-shared.conf`，且不能与 site 文件里已有的重名
- 写到 `/etc/lasitan`、装包、绑低端口一律走 `privilegedCommand()`，不要再直接 `exec.Command("nginx", ...)`

---

## 待补

- 【位置待指定】网络组数据是否要同步到 Master（多端一致），当前仅本地按指纹保存
- 【位置待指定】第 4、5 项优先级是否需要调整
- nginx 面板在开发预览（无后端）下 `GetNginx()` 返回空会显示 `Cannot read properties of undefined`，正式环境不受影响

