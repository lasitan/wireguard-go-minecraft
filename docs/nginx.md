# Nginx（按卡片 + 内置 ACME）实现说明

> 变更范围：`core/{nginx,models,compile}.go`、`core/config/config.go`、`master/store/{store,nginx}.go`、`master/api/nginx.go`、`master/hub/hub.go`、`agent/{nginx,acme,apply,wsclient}.go`、`src/web` 的 nginx 面板。
> 交互与视觉遵循 `docs/ui-design.md`；性能相关约定见 `docs/ui-performance.md`。

## 1. 结构：一张卡片一套 nginx

nginx 不是全局配置，而是**每张卡片各一份**：

- 任何卡片都能纳管（不再限制母卡）；母卡只是拓扑标签，面板里会显示「母卡 / 子卡」。
- 每张卡片有独立的 `NginxConfig`：`enabled` 决定「安装并纳管 / 停止并清理」。
- 默认视图是卡片列表 + 多选安装；一旦有卡片纳管，进入树杈视图（按集群或子网分组），点单个卡片进入配置。

## 2. 界面三层

1. **安装（列表）** —— 所有卡片，可多选。勾选后逐台下发 `{enabled:true, sites:[默认站点]}`，卡片自行安装 nginx。这里也是**证书库**的入口。
2. **卡片（树杈）** —— 只列已纳管的卡片，按 `cluster`（有则用）或子网前缀分组，右侧显示状态徽标（`v1.24.x` / 未运行 / 错误）。
3. **配置（单卡片）** —— 「网站列表」是主岔，每个网站可展开编辑。

## 3. 配置项

| 位置 | 字段 | 落到的 nginx 指令 |
| --- | --- | --- |
| 网站 | `name` | `server_name`（可空格分隔多个名字，最多 20 个） |
| 监听 | `listens[{port,tls,http2}]` | `listen 80;` / `listen 443 ssl http2;` |
| 证书 | `tls.certId` 或 `tls.auto`、`tls.protocols` | `ssl_certificate`、`ssl_certificate_key`、`ssl_protocols`、`ssl_session_cache` |
| WebSocket | `ws.enabled / compression / readTimeout / sendTimeout` | `Upgrade`+`Connection` 头、`proxy_read_timeout`、`proxy_send_timeout`；`compression:on` 时透传 `Sec-WebSocket-Extensions` |
| gRPC | `grpc.enabled / socketKeepalive / readTimeout / sendTimeout / connectTimeout / bufferSize` | `grpc_pass`、`grpc_socket_keepalive`、`grpc_*_timeout`、`grpc_buffer_size` |
| HTTP | `http.clientMaxBodySize / keepaliveTimeout / sendTimeout / proxyConnectTimeout / proxyReadTimeout / proxySendTimeout / gzip(+level,types) / accessLog` | 同名指令；`accessLog:false` → `access_log off;` |
| 路由 | `locations[{path,match,kind,target|root}]` | `location` + `proxy_pass` / `grpc_pass` / `root`+`try_files` |

**证书规则**：只要站点没有任何 TLS 监听端口（例如只有 `:80`），就**不允许**配置证书——UI 隐藏证书选择，后端 `ValidateNginxConfig` 同样拒绝。

> nginx 自身不能压缩 WebSocket 载荷（permessage-deflate 是端到端的）；`ws.compression=on` 的语义是「透传客户端的扩展协商」，交给后端决定。

## 4. 证书：内置 ACME，证书库只读

证书库**不再接受手工粘贴**，只有两条操作：**下载**（zip）和**删除**。证书来自卡片自己的内置 ACME 客户端。

为什么签发在卡片而不是 Master：HTTP-01 校验必须打到**真正提供该域名服务**的机器，也就是装 nginx 的那张卡片。Master 只保存策略与结果。

流程：

```mermaid
flowchart LR
  A[站点勾选 自动申请并续期] --> B[RenderNginx 生成 AcmeDomains]
  B --> C[卡片 reconcile 前 ensureCerts]
  C -->|即将到期或缺失| D[acme.Client 下单 HTTP-01]
  D --> E[写 /etc/lasitan/nginx/acme/.well-known/acme-challenge/token]
  E --> F[nginx 或临时 :80 监听应答]
  F --> G[写 certs/acme/<primary>.crt|.key]
  G --> H[NginxStatus.certs 上报]
  H --> I[Master upsert 证书库 source=acme]
```

关键点：

- **路径约定**：`core.AcmeCertBase(domain)` = `/etc/lasitan/nginx/certs/acme/<primary>`；Master 渲染配置时也按同一函数取路径，两边不会漂移。
- **webroot**：`/etc/lasitan/nginx/acme`。开启 ACME 时主配置会加一个 `listen 80 default_server` 的兜底 server，且每个站点块都插入 `location ^~ /.well-known/acme-challenge/`，所以无论请求落到哪个块都能过关。首次签发时 nginx 可能还没起来，`serveChallenge()` 会额外尝试临时占用 `:80`。
- **续期窗口**：`renewBeforeDays`（默认 30，上限 89）。每次 reconcile 都会检查到期时间，进入窗口就重新签发；续期成功会强制 reload。
- **失败降级**：签发失败时若本地没有证书，会写一张 7 天自签证书，让 `nginx -t` 能过、站点能起，同时把错误写进 `NginxStatus.certs[].error` 并在面板上显示。ACME 出错**不会**让隧道 revision 失败。
- **删除语义**：证书被任何站点引用（无论手动还是自动）时拒绝删除。想停掉某域名，先把站点的「自动申请并续期」关掉，再删证书。
- **账号**：每张卡片在 `/var/lib/lasitan-acme/account.key` 保留一个 ACME 账号（ECDSA P-256），首次签发时自动注册。
- **Master 配置**（`lasitan-cluster-master.json`）：

```json
"acme": { "enabled": true, "email": "ops@example.com", "renewBeforeDays": 30 }
```

`directoryUrl` 可指向测试 CA（如 Pebble / staging），留空走 Let's Encrypt 生产环境。

## 5. 下发与落盘

Master 负责渲染，Agent 只负责执行——模板逻辑留在可单测的 Go 里：

```
Mesh node.nginx ──RenderNginx()──> DesiredNginx{Enabled,Hash,Files{path:body},Certs[],Acme,AcmeDomains[]}
                                        │  （随 DesiredConfig 一起 JSON 下发）
                                        ▼
        /etc/lasitan/nginx/nginx.conf
        /etc/lasitan/nginx/sites/<siteID>.conf
        /etc/lasitan/nginx/certs/<certID>.crt|.key      （旧的手动证书）
        /etc/lasitan/nginx/certs/acme/<domain>.crt|.key （卡片自签/ACME）
        /etc/lasitan/nginx/acme/.well-known/acme-challenge/<token>
```

Agent 侧（`agent/nginx.go` + `agent/acme.go`）：

1. 先跑 `ensureCerts()`：证书是站点能否通过 `nginx -t` 的前提。
2. `probeNginx()` 探版本；缺则按 `apt-get / dnf / yum / apk / zypper` 安装（3 分钟超时）。
3. 写入 `.new` 目录（`certs/acme` 从线上目录复制过来，不能被重建冲掉）→ 与线上目录交换（`.bak` 保底）。
4. `nginx -t -c /etc/lasitan/nginx/nginx.conf`，失败则回滚 `.bak`。
5. 已运行则 `nginx -s reload`，未运行则用我们的 conf 启动。
6. `Hash` 相同、进程在跑、且本轮没有新证书时跳过全部写盘。

**失败策略**：nginx 的任何错误只写进 `NginxStatus.error`，**不**让 WireGuard 的 revision 应用失败。坏站点不能把隧道拖下水。

关闭/移除时 Agent 停止我们的实例并把目录改名为 `nginx.disabled`，不会 `rm` 掉现场。

## 6. 状态回传

- Agent 在握手后立刻上报一次（`probeNginxStatus()`，含从磁盘扫描到的 ACME 证书），所以没纳管的卡片也能显示「是否已装」，且证书库能自动补齐。
- 每次 nginx 协调完成后再报一次：`installed / version / running / managed / appliedHash / error / certs[]`。
- 通道：`wire.TypeNginxStatus`；Master 在内存里按 nodeID 缓存状态，并把 `certs[]` upsert 进证书库（`source=acme`，按「卡片 + 主域名」去重）。

## 7. API

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/nginx` | `{nodes:[{id,name,cluster,address,listenPort,online,disabled,mother,nginx,status}], certs:[...], acme:{enabled,email,directoryUrl,renewBeforeDays}}` |
| PUT | `/api/nginx/node?id=` | 写入该卡片配置并 `pushAll()`；`{enabled:false}` = 停止并清理 |
| DELETE | `/api/nginx/node?id=` | 清空站点并停用（等价于写入 `{enabled:false}`） |
| GET | `/api/nginx/certs?id=` | 下载 zip：`fullchain.pem` + `privkey.pem` + `README.txt` |
| DELETE | `/api/nginx/certs?id=` | 仍被任何站点引用时拒绝删除 |

没有 `POST /api/nginx/certs`：写入路径在需求上被移除了，证书只能由卡片上报。前端下载走 `fetch` + Blob（鉴权是 Bearer token，普通 `<a>` 带不上头）。

全部需要管理员 Bearer token（与 `/api/mesh` 同一套会话）。

## 8. 已知边界

- 卡片离线时保存会成功，`pushAll()` 跳过未连接节点；卡片重连时 `DesiredForNode` 重新编译，配置自动补上。
- 证书库共用一份视图，但每张卡片的私钥只存在该卡上；`master` 收到的是上报副本，仅用于下载。
- 站点级 `ws/grpc/http` 有默认值，`location` 上可覆盖（API/模型已支持，当前 UI 只暴露站点级）。
- 端口冲突不做跨站点检查：多站点抢同一端口时 `nginx -t` 会报错，错误会显示在卡片状态里。
- `Merge` 编辑（`PUT /api/mesh`）不会丢 nginx：`PreserveServerFields` 在字段缺失时保留原值。
- 自动证书要求域名解析到该卡片且 `:80` 可达；通配符域名会被拒绝（HTTP-01 无法校验）。