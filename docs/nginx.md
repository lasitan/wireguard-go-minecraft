# Nginx（按母卡）实现说明

> 变更范围：`core/nginx.go`、`core/compile.go`、`master/store/{store,nginx}.go`、`master/api/nginx.go`、`master/hub/hub.go`、`agent/{nginx,apply,wsclient}.go`、`src/web` 的 nginx 面板。
> 交互与视觉遵循 `docs/ui-design.md`；性能相关约定见 `docs/ui-performance.md`。

## 1. 结构：一张母卡一套 nginx

nginx 不再是一份全局配置，而是**每个母卡各一份**：

- 只有母卡（`listenPort > 0` 的节点）可以纳管；客户端卡片不参与（`PutNodeNginx` 会拒绝）。
- 每张母卡有独立的 `NginxConfig`：`enabled` 决定「安装并纳管 / 停止并清理」。
- 默认视图是母卡列表 + 多选安装；一旦有母卡纳管，进入树杈视图（按子网或集群分组），点单个母卡进入配置。

## 2. 界面三层

1. **安装（列表）** —— 所有母卡，可多选。勾选后逐台下发 `{enabled:true, sites:[默认站点]}`，母卡自行安装 nginx。这里也是**证书库**的入口。
2. **母卡（树杈）** —— 只列已纳管的母卡，按 `cluster`（有则用）或子网前缀分组，右侧显示状态徽标（`v1.24.x` / 未运行 / 错误）。
3. **配置（单母卡）** —— 「网站列表」是主岔，每个网站可展开编辑。

## 3. 配置项

| 位置 | 字段 | 落到的 nginx 指令 |
| --- | --- | --- |
| 网站 | `name` | `server_name` |
| 监听 | `listens[{port,tls,http2}]` | `listen 80;` / `listen 443 ssl http2;` |
| 证书 | `tls.certId`、`tls.protocols` | `ssl_certificate`、`ssl_certificate_key`、`ssl_protocols`、`ssl_session_cache` |
| WebSocket | `ws.enabled / compression / readTimeout / sendTimeout` | `Upgrade`+`Connection` 头、`proxy_read_timeout`、`proxy_send_timeout`；`compression:on` 时透传 `Sec-WebSocket-Extensions` |
| gRPC | `grpc.enabled / socketKeepalive / readTimeout / sendTimeout / connectTimeout / bufferSize` | `grpc_pass`、`grpc_socket_keepalive`、`grpc_*_timeout`、`grpc_buffer_size` |
| HTTP | `http.clientMaxBodySize / keepaliveTimeout / sendTimeout / proxyConnectTimeout / proxyReadTimeout / proxySendTimeout / gzip(+level,types) / accessLog` | 同名指令；`accessLog:false` → `access_log off;` |
| 路由 | `locations[{path,match,kind,target|root}]` | `location` + `proxy_pass` / `grpc_pass` / `root`+`try_files` |

**证书规则**：只要站点没有任何 TLS 监听端口（例如只有 `:80`），就**不允许**配置证书——UI 隐藏证书选择，后端 `ValidateNginxConfig` 同样拒绝。这是为了避免生成 `ssl_certificate` 却无 `ssl` 监听的非法配置。

> nginx 自身不能压缩 WebSocket 载荷（permessage-deflate 是端到端的）；`ws.compression=on` 的语义是「透传客户端的扩展协商」，交给后端决定。

## 4. 下发与落盘

Master 负责渲染，Agent 只负责执行——模板逻辑留在可单测的 Go 里：

```
Mesh node.nginx ──RenderNginx()──> DesiredNginx{Enabled,Hash,Files{path:body},Certs[]}
                                        │  （随 DesiredConfig 一起 JSON 下发）
                                        ▼
        /etc/lasitan/nginx/nginx.conf
        /etc/lasitan/nginx/sites/<siteID>.conf
        /etc/lasitan/nginx/certs/<certID>.crt|.key
```

Agent 侧（`agent/nginx.go`）：

1. `probeNginx()` 探版本；缺则按 `apt-get / dnf / yum / apk / zypper` 安装（3 分钟超时）。
2. 写入 `.new` 目录 → 与线上目录交换（`.bak` 保底）。
3. `nginx -t -c /etc/lasitan/nginx/nginx.conf`，失败则回滚 `.bak`。
4. 已运行则 `nginx -s reload`，未运行则用我们的 conf 启动。
5. `Hash` 相同且进程在跑时跳过全部写盘。

**失败策略**：nginx 的任何错误只写进 `NginxStatus.error`，**不**让 WireGuard 的 revision 应用失败。坏站点不能把隧道拖下水。

关闭/移除时 Agent 停止我们的实例并把目录改名为 `nginx.disabled`，不会 `rm` 掉现场。

## 5. 状态回传

- Agent 在握手后立刻上报一次（`probeNginxStatus()`），所以没纳管的母卡也能显示「是否已装」。
- 每次 nginx 协调完成后再报一次：`installed / version / running / managed / appliedHash / error`。
- 通道：`wire.TypeNginxStatus`（JSON 负载）；Master 只在内存里按 nodeID 缓存，不落库（状态是易失的）。

## 6. API

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/nginx` | `{nodes:[{id,name,cluster,address,listenPort,online,disabled,nginx,status}], certs:[...]}` |
| PUT | `/api/nginx/node?id=` | 写入该母卡配置并 `pushAll()`；`{enabled:false}` = 停止并清理 |
| DELETE | `/api/nginx/node?id=` | 清空站点并停用（等价于写入 `{enabled:false}`） |
| POST | `/api/nginx/certs` | `{name,certPem,keyPem}`，校验私钥与证书匹配后入库 |
| DELETE | `/api/nginx/certs?id=` | 仍被任何站点引用时拒绝删除 |

全部需要管理员 Bearer token（与 `/api/mesh` 同一套会话）。

## 7. 已知边界

- 母卡离线时保存会成功，`pushAll()` 跳过未连接节点；母卡重连时 `DesiredForNode` 重新编译，配置自动补上。
- 证书库共用一份；实际下发时只带该母卡引用到的证书。
- 站点级 `ws/grpc/http` 有默认值，`location` 上可覆盖（API/模型已支持，当前 UI 只暴露站点级）。
- 端口冲突不做跨站点检查：多站点抢同一端口时 `nginx -t` 会报错，错误会显示在母卡状态里。
- `Merge` 编辑（`PUT /api/mesh`）不会丢 nginx：`PreserveServerFields` 在字段缺失时保留原值。
