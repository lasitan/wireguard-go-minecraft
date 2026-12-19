# 自升级链路（Web 一键升级）：无缝升级、WS 回送、母卡代下

本文说明 v2.20.0 起「在 Web 面板点更新」这条链路的设计，重点是三个曾经导致升级失败的问题：

1. 点完更新后母卡没有真的升上去（或升上去了但页面永远停在「重启中」）
2. 升级进度只能靠前端 4s 轮询 HTTP
3. 卡片访问不了 GitHub 就升不了；多台机器各自下一份同样的包

## 1. 一次点击发生了什么

```text
浏览器  --POST /api/version/upgrade-->  母卡 api.handleUpgrade
                                           ├─ 算目标机器数 → 决定是否代下安装包（第 4 节）
                                           ├─ 卡片：hub.RequestUpdate(UpdateCmd)  → 卡片起 updater
                                           ├─ 母卡：update.SpawnDetached(...)     → 本机起 updater
                                           └─ 写入 upgradeTracker（落盘 upgrade-state.json）
母卡    --TypeUIUpgrade（WS 推送）-->    浏览器；WS 断开时 /api/version.upgrades 兜底
```

进度只有母卡一个权威来源（`upgradeTracker`），浏览器不再自己猜测。

## 2. 母卡自身为什么以前升不上去

`upgradeMaster` 原来的调用是 `update.SpawnDetached(update.SpawnOptions{Force: force})`，**不带 release manifest**。于是 detached 的 updater 在重启窗口里还要自己再访问一次 `api.github.com`：

- 网络受限（CN、公司网、只放行 443 的部分域名等）→ updater 直接失败，服务根本没被替换，页面只看到「升级进程已启动」然后等 6 分钟超时
- 版本信息本身获取失败时，旧代码还会返回「已是最新版本」，把失败伪装成成功

现在的做法：

- `upgradeMaster` 必须先有 `updates.Status().Release`，否则明确报错（带 `status.Error` 与「请手动执行升级命令」），不再假成功
- manifest 一定随 `--release=` 传给 updater，**升级过程中不再访问 GitHub 查询版本**
- 安装包先由母卡自己下到缓存，再复制到 `/tmp/lasitan-cluster-update`，通过 `--pkg-dir=` 交给 updater。updater 优先用本地文件（校验 size + sha256），装完即删
- 下载失败仍继续升级：此时不带 `--pkg-dir`，updater 回落到在线下载，行为与旧版一致

配套的状态落盘让「升级成功」可见：点更新时母卡把 `master` 目标写成 `running` 并写 `upgrade-state.json`；重启后的新进程在 `reconcile()` 里发现 `to` 等于 `update.Current()`，直接标成 `done`，通过 WS 推给浏览器，浏览器再刷到新 UI。

## 3. 升级状态：WS 推送 + HTTP 兜底

- 帧：`wire.TypeUIUpgrade = 0x4C`，载荷是 JSON `upgradeReport{targets[], atMs}`；每项 `{key,name,phase,message,from,to,atMs}`，`key` 是 node id 或 `"master"`
- 推送时机：目标状态变化（`uiDirtyUpgrade` 脏位，120ms 防抖）+ 新连接首帧快照
- 完成判定：卡片重连后 Hello 带的版本 ≥ `to` → `done`（`observeAgents`）；母卡重启后版本比对 → `done`（`reconcile`）
- 失败判定：agent ack 失败立即 `failed`；15 分钟没等到新版本 → `failed`（`uiHub.periodic` 里 `sweep`）
- HTTP 兜底：`GET /api/version` 增加 `upgrades` 字段（同一份 `upgradeReport`）。前端 `isLive()` 为假时 4s 轮询它，走的还是原来那条 GET
- 前端：`app/UpgradeActions.ts` 用 `applyUpgradeReport` 合并推送（母卡结论覆盖点击时的乐观状态）；**只有本页亲历 `running|sending → done` 才刷新**（母卡做完 10 分钟内仍会把这个 `done` 推给每个新连接，若把陈旧结论当「刚完成」就会无限刷新），同一 `atMs` 用 `sessionStorage` 去重，最多刷一次；本地只保留「15 分钟超时」这一道保险

## 4. 母卡代下安装包：一台机器一份，多台也只下一份

新增 `src/master/updatefeed`（进程内缓存）：

- `POST /api/version/upgrade` 里算一次 `packageRelay(...)`：
  - 目标机器 ≥ 2（`pkgRelayMinTargets`）→ 代下
  - 或者任一目标 `GeoCountryCode == CN`（大概率访问不了 GitHub）→ 代下
  - 单机且非 CN → 不代下，卡片直接走 GitHub（带 `ghfast.top` 代理），不浪费母卡带宽
- 代下时 `updatefeed.Issue(rel, refs)` 发一张票据（32 位随机 hex，绑定「这一个 release 的资产集合」，30 分钟有效），URL 形如
  `http(s)://<面板地址>/api/agent/update/pkg?t=<ticket>`，随 `UpdateCmd.PkgURL` 下发
- 卡片 updater 用 `--pkg-url=` 带上它；`DownloadAsset` 拼 `&name=<asset>` 请求，母卡：
  - 校验票据 + 资产名属于该 release（票据不能当通用下载器用）
  - `Ensure()` 按资产名做 single-flight 下载 + size/sha256 校验，**N 台机器只从外网拉一次**
  - `http.ServeContent` 直出（支持 Range）
- 删除：所有预期机器都取过包后再等 2 分钟（`pkgSettle`，避开重试与并发 Range）就删；没人取则 20 分钟（`pkgIdle`）后删；母卡启动时 `Prune()` 清掉上一轮的残留。卡片侧装完即删（沿用 `defer os.Remove`）
- 失败兜底：票据过期/母卡不可达/校验失败 → updater 打一行日志后回退 GitHub 下载，升级不会因为代下失败而失败

`UpdateCmd.PkgURL` 是**尾部可选字段**：旧卡片解析完 `Release` 就停，多余字节被忽略，因此新旧混部不会互相踢掉。

## 5. 代码位置

| 关注点 | 位置 |
| --- | --- |
| 升级下发 / 代下判定 / 母卡自升级 | `src/master/api/server_upgrade.go` |
| 升级状态与落盘 | `src/master/api/upgrade_state.go` |
| 安装包缓存与票据 | `src/master/updatefeed/updatefeed.go`、`src/master/api/server_updatefeed.go` |
| WS 推送 | `src/master/api/ui_ws.go`（`uiDirtyUpgrade`、`upgradeFrame`） |
| 帧与命令 | `src/core/wire/ui.go`（`TypeUIUpgrade`）、`src/core/wire/update.go`（`PkgURL`） |
| updater 取包顺序 | `src/update/pkgsource.go`、`src/update/command.go`（`--pkg-url` / `--pkg-dir`） |
| 前端 | `src/web/src/app/UpgradeActions.ts`、`app/LiveSocket.ts`、`api/uiWire.ts`、`core/models.ts` |

## 6. 验证

```powershell
$env:GOPROXY = "https://goproxy.cn,direct"
go build ./...
go test ./src/test/master/api/ ./src/test/master/updatefeed/ ./src/test/update/ ./src/test/core/wire/
cd src\web; .\node_modules\.bin\tsc.cmd --noEmit -p tsconfig.json; .\node_modules\.bin\vite.cmd build
```

新增用例：

- `src/test/master/updatefeed/`：并发只下一次、票据鉴权、越权资产名被拒、全机组取完后删除、空闲回收、启动清理、母卡自升级取包
- `src/test/master/api/upgrade_test.go`：两台机器共享一个 `PkgURL` 且源站只被拉一次、单机不代下、ack 失败落到 `failed`、无版本信息时给出明确错误、报告跨重启保留、`TypeUIUpgrade` 真的推到浏览器
- `src/test/update/pkgsource_test.go`：主控包优先、失败回落 GitHub、本地包目录直装、损坏缓存被拒、路径穿越被拦
- `src/test/core/wire/update_test.go`：`PkgURL` 往返、旧解码器忽略尾字段

## 7. 升级前断流，升级后自恢复

卡片收到 `TypeUpdate` 并 ack 之后，agent 立刻 `quiesce()`：`device.Down()` 关掉监听端口与全部 peer，端口转发 `Reconcile(nil)` 停掉所有监听。原因是升级要「换二进制 + 重启服务」，只要端口上还有流量在飞，旧进程的 close 可能拖住重启、新进程又抢不到端口，升级就报失败。

- 恢复不写任何额外状态：新进程照常建 device、绑端口、连主控，主控推当前 revision，`appliedRev` 从 -1 开始，自然全量重建 peer 与转发
- 升级失败也不会一直断网：`quiesce` 起了一个 3 分钟的兜底定时器（`quiesceGrace`），进程还活着就 `resume()`，重新 `Up()` 并把最后一份配置整体重放（`appliedRev` 置 -1 强制全量而不是热 diff）
- 升级期间收到的 `ConfigPush` 只更新 `newestRev`，不落地：否则会把刚断开的端口又绑回去，等于没断
- 退出路径加了硬上限：`core.RunWithTimeout(5s, ...)` 包住 teardown（systemd 的 `TimeoutStopSec`、Windows SCM 的 30s 都不该被一个卡住的 socket close 拖爆）

## 8. 已知限制

- 代下地址由**浏览器访问母卡时的 host**推导（含 `X-Forwarded-Proto/Host`）。如果管理面走域名、卡片却只能走内网 IP，代下会失败并自动回落 GitHub
- 票据只放在 updater 的命令行参数里（同机 root 可见）；它只允许下载该 release 的资产，30 分钟过期，且不能横向扩展
- 卡片目前不上报 OS/架构，母卡按「资产名」懒加载缓存；同一 release 的 deb 与裸二进制各算一份