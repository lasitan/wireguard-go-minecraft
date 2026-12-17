# 控制通道与前端推送（v2.19.0）

本项目有两条长连接：**卡片 ↔ 母卡**的控制通道（配置下发、统计上报、升级指令），
以及**浏览器 ↔ 母卡**的 UI 推送通道（拓扑、在线状态、流量曲线）。v2.19.0 起前者默认
走 gRPC，后者把最后一条 HTTP 轮询（历史流量曲线）也改成推送。

## 1. 为什么不是「再开一个端口」

gRPC 需要 HTTP/2。母卡本来就在 `listen`（默认 `:8443`）上提供 REST + 内嵌 UI，
如果为 gRPC 另开一个端口，就要多一条防火墙规则、多一个反代配置、多一个
「卡片扫不到端口」的故障面。

做法是把两条协议**复用到同一个监听**：

- 明文部署：`h2c.NewHandler(...)`（`golang.org/x/net/http2/h2c`）让 HTTP/1.1 与
  prior-knowledge HTTP/2 共存
- TLS 部署：`ListenAndServeTLS` 通过 ALPN 自动协商 h2，gRPC 客户端用同一套系统根证书
- 路由：`api.grpcMux` 只看 `r.ProtoMajor == 2 && Content-Type: application/grpc`，
  命中交给 `grpc.Server.ServeHTTP`，其余照旧进 REST mux

因此卡片侧的配置不变，`masterUrl` 一个地址同时是 API、UI 和 gRPC。

## 2. 不引入 protoc

服务用**手写 ServiceDesc** 注册，消息体是 `google.protobuf.BytesValue`：

```go
const (
    ServiceName = "lasitan.cluster.Link"
    StreamName  = "Channel"
    Method      = "/lasitan.cluster.Link/Channel" // 双向流
)
```

载荷就是既有的 `wire.EncodeFrame` 帧（`[u8 type][u32 seq][payload]`），所以
`Hello / HelloAck / ConfigPush / ConfigAck / Stats / Ping / Pong / Update / NginxStatus`
这套消息**一套代码两种传输**，不需要 `.proto`、不需要 codegen、也不会出现
「gRPC 版的协议忘了跟进」这种漂移。

包位置：`src/core/grpclink/grpclink.go`

| 成员 | 作用 |
| --- | --- |
| `Register(gs, handler)` | 手写 `grpc.ServiceDesc` 注册双向流 |
| `NewServer(handler, opts...)` | 带上 1MiB 帧上限的 `*grpc.Server` |
| `Dial(target, secure)` | 建立连接，`secure` 时用系统根证书（与 `wss://` 同信任模型） |
| `Open(ctx, cc)` | 开一条 `Channel` 流，得到 `Stream`（`Recv/Send/Close`） |
| `Target(masterURL)` | URL → `host:port` + 是否 TLS，缺端口时补 443/80 |

## 3. 会话层与传输层分离

改造前 `hub.agentConn.ws *websocket.Conn`、`agent.wsClient` 的方法都把
`*websocket.Conn` 当参数，传输与业务缠在一起。现在两端各有一个同形状的接口：

```go
// master：src/master/hub/link.go
type agentLink interface {
    kind() uint8                              // wire.LinkWS / wire.LinkGRPC
    read(ctx context.Context) ([]byte, error) // 一帧
    write(ctx context.Context, b []byte) error
    close()
    reject(reason string)
}

// agent：src/agent/link.go
type agentLink interface {
    read(ctx context.Context) ([]byte, error)
    write(ctx context.Context, b []byte) error
    close()
}
```

`hub.serve(link, remote)` 承担握手、注册、HelloAck、配置首发、读写循环；
`wsClient.session(ctx, transport, dial)` 承担 Hello、统计循环、帧分发。两者都只认接口，
所以 gRPC 与 WebSocket 走的是**同一条代码路径**，行为不会分叉。

gRPC 没有「每次 Recv 的超时」，两端的 `read` 都用「goroutine 收 + `select` 等 ctx」
实现读超时；流本身靠 gRPC keepalive（服务端 30s ping / 10s timeout）判活。

## 4. 连接选择顺序

`agent.ConfigLoop` 每轮：

1. `ensureEnrolled` —— HTTP `GET /api/agent/config` 探活，401 时 `POST /api/agent/enroll`
2. `wsClient.run` 依次尝试 **gRPC → WebSocket**
   - gRPC 成功：`master link up (grpc, node …)`
   - gRPC 失败（老母卡没有该服务、反代不支持 h2）：自动降级 WS，日志 `(ws, …)`
3. 两者都失败：HTTP 轮询 `GET /api/agent/config`（带 `If-None-Match`）跑 1 分钟再重试
4. 指数退避 1s → 1min（带 jitter）

母卡的 `presence` 帧里 `link` 字段为 `0=offline / 1=http / 2=ws / 3=grpc`，
面板徽标、`/api/nodes/stats` 的 `link` 字符串（`grpc`）都据此显示。

## 5. 前端：流式数据全部走 `/api/ui/ws`

| 数据 | 帧 | 触发 | HTTP 兜底 |
| --- | --- | --- | --- |
| 拓扑 / 元信息 / 版本 | `UIMesh` `UIMeta` `UIVersion` | 变更即时推（120ms 合并） | `Session.refresh` 每 8s，仅在 `!isLive()` 时 |
| 在线状态 / 速率 | `UIPresence` | 每 2s | 同上 |
| 单节点详情 | `UINodeStats` | 订阅后立即推 + 每 2s | `useNodeStats` 2s 轮询，仅 `!isLive()` |
| **历史流量曲线** | `UITrafficSub` → `UITraffic` | 订阅后立即推 + 每 15s | `TrafficTab` 30s 轮询，仅 `!isLive()` |

- `UITrafficSub`（`0x4A`）载荷：`[u16 len]nodeId[u16 len]range`，空 `nodeId` 表示退订
- `UITraffic`（`0x4B`）载荷：JSON `{nodeId, range, step, points}`，与
  `GET /api/nodes/traffic` 的响应体同构，前端两条路径复用同一渲染
- 服务端 `uiHub.pushSubscribedTraffic()`：按「每种 (node, range) 只构造一帧」再分发，
  单连接 15s 节流（`uiTrafficEvery`），曲线最细粒度是 1 分钟，推送频率已经够新
- 断线重连后 `UIHelloAck` 会重放 `UISubscribe` 与 `UITrafficSub`，面板不需要自己重订

## 6. 改动清单

- 新增 `src/core/grpclink/`、`src/master/hub/link.go`、`src/agent/link.go`、`src/agent/controlclient.go`（原 `wsclient.go`）
- `src/master/api/server.go`：`grpcMux` + `h2c` 包装 + keepalive
- `src/core/wire/ui.go`：`LinkGRPC`、`TypeUITrafficSub`、`TypeUITraffic`、`UITrafficSub`
- `src/master/api/ui_ws.go`：traffic 订阅与推送；`server_nodes.go`：抽出 `trafficSeries`
- 前端：`api/uiWire.ts`、`app/LiveSocket.ts`、`pages/agentPanel/TrafficTab.tsx`、
  `core/models.ts`（`LinkKind` 增加 `grpc`，`TrafficSeries` 增加 `nodeId`）
- `go.mod`：新增 `google.golang.org/grpc v1.68.0`、`google.golang.org/protobuf v1.34.2`

## 7. 验证

```powershell
$env:GOPROXY = "https://goproxy.cn,direct"
go build ./...
go vet ./src/core/ ./src/agent/ ./src/master/... ./src/update/
go test ./src/...
cd src\web; .\node_modules\.bin\tsc.cmd --noEmit -p tsconfig.json; .\node_modules\.bin\vite.cmd build
```

新增用例：

- `src/test/core/grpclink/`：手写 ServiceDesc 的双向流往返、`Target` 解析
- `src/test/master/api/grpc_link_test.go`：真实母卡 + h2c，卡片用 gRPC 完成
  Hello/HelloAck、收到首个配置推送、`LinkKind` 为 `grpc`、REST 仍同端口可用、
  错误 token 回 `ErrCodeAuth`
- `src/test/agent/link_test.go`：同一母卡上 gRPC 与 WS 都能握手成功，坏 token 被拒

## 8. 已知限制

- 明文部署的 gRPC 是 h2c（不加密），与 HTTP 一样依赖网络层安全；需要加密就用 TLS 部署
- 若前面挂反向代理，必须放行 HTTP/2（或直接让卡片连母卡端口），否则会静默降级到 WS
- `grpc.Server` 只注册了一个流方法；将来要加 unary 方法（比如探活）需要补 `Methods` 段