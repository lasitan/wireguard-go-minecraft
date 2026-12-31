# Nginx（按卡片 + 内置 ACME）实现说明

> 变更范围：`core/{nginx,models,compile}.go`、`core/config/config.go`、`master/store/{store,nginx}.go`、`master/api/nginx.go`、`master/hub/hub.go`、`agent/{nginx,acme,apply,wsclient}.go`、`src/web` 的 nginx 面板。
> 交互与视觉遵循 `docs/ui-design.md`；性能相关约定见 `docs/ui-performance.md`。

## 1. 结构：一张卡片一套 nginx

nginx 不是全局配置，而是**每张卡片各一份**：

- 任何卡片都能纳管（不再限制母卡）；母卡只是拓扑标签，面板里会显示「母卡 / 子卡」。
- 每张卡片有独立的 `NginxConfig`：`enabled` 决定「安装并纳管 / 停止并清理」。
- 默认视图是卡片列表 + 多选安装；一旦有卡片纳管，进入树杈视图（按集群或子网分组），点单个卡片进入配置。

## 2. 界面三层 + 证书页

面板是**全屏**的：从底栏 dock 点 Nginx 后，线图、网络组和卡片都不再渲染，整个视口交给面板，栏位与证书列表才有地方铺开。

1. **安装（列表）** —— 所有卡片，可多选。勾选后逐台下发 `{enabled:true, sites:[默认站点]}`，卡片自行安装 nginx。默认站点的 `server_name` 取**卡片地址**（去掉掩码与端口，如 `10.7.0.5/24` → `10.7.0.5`，取不出就 `_`），**不能取卡片名称**：名称是自由文本（多为中文），而 `server_name` 只接受主机名字符，用名称播种会被 Master 以 `invalid server_name` 拒绝，安装直接失败；历史上存下来的非法名称在安装时按地址重建，站点名称字段非法时保存前就报错。这里也是**证书库**的入口。
2. **卡片（树杈）** —— 只列已纳管的卡片，按 `cluster`（有则用）或子网前缀分组，右侧显示状态徽标（`v1.24.x` / 未运行 / 错误）。
3. **证书** —— 一行一个**根域名**，列出该证书覆盖的域名（根域名 + 泛域名 + 各站点名）与要服务的站点，右侧是签发状态与「申请」。点「申请」把该根域名下所有站点的 443、TLS 与自动证书打开并下发；底部「全部申请」按行逐个下发。已有证书时再点只是重试：卡片上自签的占位证书不算有效证书，失败一次不会把重试卡死。
4. **配置（单卡片）** —— 「网站列表」是主岔，每个网站可展开编辑。

面板顶部有一块全局 **ACME** 折叠区（启用 / 邮箱 / 目录地址 / 提前续期天数 / 验证方式 / 泛域名 / 委派区 / API Token），不单独开页面：入口就是底栏 dock 的 Nginx，ACME 策略与纳管界面同一屏，省掉“管理域名”那层跳转。保存即写入 Master 并 `pushAll()`，所有卡片下一次协调就拿到新策略。

## 3. 配置项

| 位置 | 字段 | 落到的 nginx 指令 |
| --- | --- | --- |
| 网站 | `name` | `server_name`（可空格分隔多个名字，最多 20 个；只接受 `A-Za-z0-9.*_~-`，中文名称不是合法值） |
| 监听 | `listens[{port,tls,http2}]` | `listen 80;` / `listen 443 ssl http2;` |
| 证书 | `tls.certId` 或 `tls.auto`、`tls.protocols` | `ssl_certificate`、`ssl_certificate_key`、`ssl_protocols`、`ssl_session_cache` |
| WebSocket | `ws.enabled / compression / readTimeout / sendTimeout` | `Upgrade`+`Connection` 头、`proxy_read_timeout`、`proxy_send_timeout`；`compression:on` 时透传 `Sec-WebSocket-Extensions` |
| gRPC | `grpc.enabled / socketKeepalive / readTimeout / sendTimeout / connectTimeout / bufferSize` | `grpc_pass`、`grpc_socket_keepalive`、`grpc_*_timeout`、`grpc_buffer_size` |
| HTTP | `http.clientMaxBodySize / keepaliveTimeout / sendTimeout / proxyConnectTimeout / proxyReadTimeout / proxySendTimeout / gzip(+level,types) / accessLog` | 同名指令；`accessLog:false` → `access_log off;` |
| 路由 | `locations[{path,match,kind,target|root}]` | `location` + `proxy_pass` / `grpc_pass` / `root`+`try_files` |

**证书规则**：只要站点没有任何 TLS 监听端口（例如只有 `:80`），就**不允许**配置证书——UI 隐藏证书选择，后端 `ValidateNginxConfig` 同样拒绝。

> nginx 自身不能压缩 WebSocket 载荷（permessage-deflate 是端到端的）；`ws.compression=on` 的语义是「透传客户端的扩展协商」，交给后端决定。

**超时合并**：WS 的 `readTimeout / sendTimeout` 与 HTTP 的 `proxyReadTimeout / proxySendTimeout` 落到 nginx 是**同一组指令**，同一个 `location` 里只能出现一次。生成器先合并再写：WS 开启时以 WS 值为准，只输出一行 `proxy_read_timeout` / `proxy_send_timeout`。重复写会被 nginx 判为 `directive is duplicate`，整份配置直接拒收，卡片上的所有站点一起下线。

**结构约束**：`server` 只能出现在 `http {}` 内。主配置的 `include`、ACME 兜底站点都必须写在 `http` 的闭合花括号之前；写到外面会得到 `"server" directive is not allowed here`，同样是整份拒收。

**校验前置**：`ValidateNginxConfig` 会先拒绝「同一站点端口重复」与「同一 `match+path` 重复 `location`」，这两类错误 nginx 也整份拒收，提前在 Master 侧报清楚比等卡片回 `nginx -t` 失败更好定位。

## 4. 证书：内置 ACME，证书库只读

证书库**不再接受手工粘贴**，只有两条操作：**下载**（zip）和**删除**。证书来自卡片自己的内置 ACME 客户端。

为什么签发在卡片而不是 Master：证书私钥只在终止 TLS 的那张卡片上，Master 只保存策略与结果。验证方式有两种：

- **HTTP-01**（`challenge: http`）：校验请求打在真正提供该域名服务的卡片 :80 上，只能校验具体主机名。
- **DNS-01 + DCV 委派**（`challenge: dns`，面板默认）：站点侧通常只放一条 CNAME，`_acme-challenge.example.com → example.com.<委派区>`，所有校验 TXT 都写进同一个委派区；token 本身就能编辑该域名的 zone 时，连这条 CNAME 也不需要，直接写标准 DNS-01 记录。站点不必开 80，适合 80 被占或整站只跑 443 的机器。

**委派区由谁应答**由 `dnsProvider` 决定，两条路都能用，面板上一个下拉切换：

- `cloudflare`（缺省）：卡片调 Cloudflare API 把 TXT 写进委派区，需要一个只对该委派区有 `Zone.DNS` 编辑权限的 token。
- `master`：委派区由 **Master 自带的权威 DNS** 应答，TXT 由卡片调 Master 的 `/api/acme/dns/txt` 写入，**不需要任何第三方账号或 token**。要做的只有两步：把委派区在上级域委派给面板上那台 NS（`dnsNs` / `dnsNsIp`），并放行 Master 的 UDP/TCP 53。

**一个委派区服务任意多个域名**：委派区是一个 zone，每张证书只占 zone 里的**一条名字**。根域名 `a.example.com` 的名是 `a.example.com.<委派区>`，另一张 `b.example.com` 的名是 `b.example.com.<委派区>`，二者互不相干，所以不需要为每个域名单独建子域，也不需要单独建 zone。唯一会撞名的情况是「根域名 + 泛域名」：两者共用 `_acme-challenge.<根域名>` 这一个校验名、值却不同，所以 Master 的 zone 支持**同名多条 TXT 并存**，按值删除，不会互相覆盖。

```mermaid
flowchart LR
  A[站点勾选 自动申请并续期] --> B[RenderNginx 生成 AcmeDomains]
  B --> C[卡片 reconcile 前 ensureCerts]
  C -->|即将到期或缺失| D{验证方式}
  D -->|HTTP-01| E[写 webroot 或临时 :80 监听]
  D -->|DNS-01 委派| F[查 _acme-challenge 的 CNAME]
  F -->|provider=cloudflare| G[调 Cloudflare 写委派区]
  F -->|provider=master| H[POST /api/acme/dns/txt]
  G --> I[公网解析可见后应答]
  H --> I
  E --> J[写 certs/acme/<primary>.crt|.key]
  I --> J
  J --> K[NginxStatus.certs 上报]
  K --> L[Master upsert 证书库 source=acme]
```

**一张证书一个根域名**：`wildcard: true` 时，同一根域名下的所有站点共用一张证书，名字集合是「根域名 + `*.根域名` + 各站点名」，文件按根域名命名（`certs/acme/example.com.crt`）。所以 `www.example.com` 与 `api.example.com` 只签一次，`a.b.example.com` 也在里面。根域名由 `core.CertApex` 取可注册后缀的最后两段（`com.cn`、`co.uk` 这类两段公共后缀单独列了表）。`wildcard: false` 时退回按站点 `server_name` 逐站点签发。泛域名只能走 DNS-01，`http` 策略下打开泛域名会被 `NormalizeNginxAcme` 拒绝。

**被泛域名覆盖的具体名字必须去掉**：CA 会拒绝同时要 `*.example.com` 和 `www.example.com` 的订单（`Domain name "www.example.com" is redundant with a wildcard domain in the same request`），而具体名字并不能多证明什么。所以 `PruneWildcardCovered()` 在两组位置剪掉这类名字：渲染时（`AutoCertGroup` 与同一根域名的多站点合并之后）以及卡片签发前（历史下发的旧名单也能自愈）。根域名本身不被自己的泛域名覆盖，会保留。副作用是「站点名是子域、泛域名开关打开」时，那张证书就是它所属可注册域的根域名与泛域名，例如站点 `fuhwa.lasitan.com` 的证书是 `lasitan.com` + `*.lasitan.com`，校验名也是 `_acme-challenge.lasitan.com`。

流程：

```mermaid
flowchart LR
  A[站点勾选 自动申请并续期] --> B[RenderNginx 生成 AcmeDomains]
  B --> C[卡片 reconcile 前 ensureCerts]
  C -->|即将到期或缺失| D{验证方式}
  D -->|HTTP-01| E[写 webroot 或临时 :80 监听]
  D -->|DNS-01 委派| F[查 _acme-challenge 的 CNAME]
  F -->|provider=cloudflare| G[调 Cloudflare 写委派区]
  F -->|provider=master| H[POST /api/acme/dns/txt]
  G --> I[公网解析可见后应答]
  H --> I
  E --> J[写 certs/acme/<primary>.crt|.key]
  I --> J
  J --> K[NginxStatus.certs 上报]
  K --> L[Master upsert 证书库 source=acme]
```

关键点：

- **路径约定**：`core.AcmeCertBase(domain)` = `/etc/lasitan/nginx/certs/acme/<domain>`，`domain` 是证书组的根域名（`wildcard:false` 时是站点首个名字）；Master 渲染配置时也按同一函数取路径，两边不会漂移。
- **webroot 只属于 HTTP-01**：`/etc/lasitan/nginx/acme`。HTTP-01 时主配置加一个 `listen 80 default_server` 的兜底 server，每个站点块插入 `location ^~ /.well-known/acme-challenge/`；**DNS-01 时这两处都不渲染**，卡片不再为校验开 80。首次签发时 nginx 可能还没起来，`serveChallenge()` 会额外尝试临时占用 `:80`。
- **DCV 委派约定**：站点先放一条 CNAME，`_acme-challenge.example.com → example.com.<委派区>`，TXT 就落在 `<域名>.<委派区>`（如 `a.example.com.acme.example.net`）。**每个域名必须指向自己的名字**：指向委派区本身（`_acme-challenge.example.com → <委派区>`）会被直接拒绝，因为顶点是所有域名共用的同一个名字，值会堆在一起，一条 UDP 应答装不下就没人能读全。面板在证书页每一行直接给出该域名该填的 `_acme-challenge.<根域名> CNAME <根域名>.<委派区>`，照抄即可。卡片先查这条 CNAME：指向自己名字时按真实目标写；指向顶点或指到区外则直接报错并给出该填的名字，不往错区里写。写完用 `1.1.1.1` 轮询到 TXT 可见才应答校验，校验完成后按记录 id 删掉（`master` 模式按 `name+value` 删，同名另一条不受影响）。
- **内置 DNS 是权威应答**（`dnsProvider: master`）：`src/master/dnssrv` 在 Master 上按 `dnsListen` 同时开 UDP 与 TCP，内存保存 `zone → 名字 → 值`，并落盘到 `<dataDir>/acme-dns.json`，所以 Master 重启不会丢掉正在校验的记录。回答范围：zone 的 SOA/NS 与 NS 名字的 glue A、以及已发布的 TXT；zone 内的其它名字回 NXDOMAIN，zone 以外回 REFUSED（不会替别人的域应答）。记录 1 小时自动过期，防止某个卡片发完就死把名字永久占住。监听失败（如 53 已被占）只把原因写进状态，不影响 Master 其它功能。
- **面板只显示委派需要的两条记录**：NS 名称与 NS 地址。上级域把委派区委派给这个 NS 之后，所有站点的校验都走这台 Master，不需要为每个域名再配一条 NS。
- **没有 CNAME 时不写约定名**：CA 在 `_acme-challenge.<域名>` 上找不到记录就回 NXDOMAIN，写 `<域名>.<委派区>` 这类只有我们自己知道的名字等于写了个没人读的记录，两分钟后必然超时。所以缺 CNAME 时先看这个 token 能不能编辑该域名自己的 zone：能就按标准 DNS-01 直接写 `_acme-challenge.<域名>`，一条 CNAME 都不用建；不能就当场报错并给出需要的记录，如 `_acme-challenge.fuhwa.lasitan.com 缺少 CNAME fuhwa.lasitan.com.acme.kongchengli.cn`。中间任何一级子域自己带 NS 委派时也算「写不进去」，父 zone 里的记录会被遮蔽。`master` 模式下没有「写进域名自己的 zone」这条退路，缺 CNAME 直接报错。
- **委派区不必自己是 zone**：Cloudflare 的 token 只能在它可见的 zone 里写记录，所以委派区填的是某个 zone 的子域时（例如填 `acme.kongchengli.cn`、token 管的是 `kongchengli.cn`），卡片会逐级向上找到这个 token 能编辑的那个 zone，记录仍写到完整名字 `…acme.kongchengli.cn`。若该子域本身已是独立 zone（有自己的 NS）而 token 看不到它，父 zone 里写的记录会被遮蔽，卡片直接报「需给 token 加上该 zone 的 DNS 编辑权限」，不等两分钟后超时。一个 zone 都看不到时，报错会列出该 token 实际可编辑的 zone 名，便于区分权限问题与拼写错误。
- **令牌是密文**：Cloudflare API Token（只需该委派区的 `Zone.DNS` 编辑权限）存在 Master 的 `meta` 里，随策略下发给卡片；`GET /api/nginx` 只回 `dnsReady`，永远不回 token。面板留空保存表示沿用已存 token，不会被清掉。
- **续期窗口**：`renewBeforeDays`（默认 30，上限 90，卡片侧同样按 89 天硬上限收敛）。每次 reconcile 都会检查到期时间，进入窗口就重新签发；续期成功会强制 reload。DNS-01 的订单预算放宽到 6 分钟，等传播用。
- **失败降级**：签发失败时若本地没有证书，会写一张 7 天自签证书，让 `nginx -t` 能过、站点能起，同时把错误写进 `NginxStatus.certs[].error` 并在面板上显示。ACME 出错**不会**让隧道 revision 失败。自签占位证书**不算已签发**（发行者等于主体即视为占位），下一次下发会重新尝试续期，占位证书不会把重试卡住一星期。
- **删除语义**：证书被任何站点引用（无论手动还是自动）时拒绝删除。想停掉某域名，先把站点的「自动申请并续期」关掉，再删证书。
- **账号**：每张卡片在 `/var/lib/lasitan-acme/account.key` 保留一个 ACME 账号（ECDSA P-256），首次签发时自动注册。密钥是长期的，所以每次续期都是「拿已有密钥再注册一次」，CA 对这种请求回 200 而不是 201，`x/crypto/acme` 把它翻译成 `acme.ErrAccountAlreadyExists` —— 这属于正常结果（客户端此时已缓存账号 URL），`alreadyRegistered()` 一并容忍它和旧服务器的 409，只有别的错误才中断签发。
- **策略来源与优先级**（`lasitan-cluster-master.json`）：

```json
"acme": {
  "enabled": true,
  "email": "ops@example.com",
  "renewBeforeDays": 30,
  "challenge": "dns",
  "dnsZone": "acme.example.net",
  "dnsProvider": "master",
  "dnsListen": ":53",
  "dnsNs": "ns1.control.example.net",
  "dnsNsIp": "203.0.113.20",
  "wildcard": true
}
```

  `challenge` 留空或 `http` 走 HTTP-01，`dns` 走上面的委派流程；`wildcard` 只允许配 `dns`。`dnsProvider` 留空即 `cloudflare`（此时用 `dnsToken`），填 `master` 则改用 `dnsListen` / `dnsNs` / `dnsNsIp` 并清空 token。面板保存在 `meta` 表之前不经过这里（种子直接读取文件），所以 `master.json` 里若已 `enabled: true` 就按文件写的方式走，未启用时面板默认 `dns` + `wildcard`。

  面板保存过的策略写在 Master 的 `meta` 表（键 `nginx_acme`），重启后仍然生效，`master.json` 只作为**首次启动的种子**（`store.SeedAcmePolicy`），不会再覆盖面板里的值。写入走 `PUT /api/nginx/acme`，落库前由 `core.NormalizeNginxAcme` 收口：邮箱必须像地址，目录地址必须是 http/https 且带主机，续期天数 1–90、留空按 30；DNS-01 时委派区必须是两段以上的合法域名；`cloudflare` 状态下启用时必须已有 token（留空则沿用已存的），`master` 模式下必须有合法的 NS 名称（走 `ValidateDNSZone`）与 IP 形式的 NS 地址，监听地址必须是 `host:port` 且端口 1–65535（留空按 `:53`）。校验失败直接 400，不会把半截策略推给卡片。保存成功后 Master 立刻按新策略重启或停掉内置 DNS，再 `pushAll()`。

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
        /etc/lasitan/nginx/acme/.well-known/acme-challenge/<token> （仅 HTTP-01）
```

Agent 侧（`agent/nginx.go` + `agent/acme.go`）：

1. 先跑 `ensureCerts()`：证书是站点能否通过 `nginx -t` 的前提。
2. `probeNginx()` 探版本；缺则按 `apt-get / dnf / yum / apk / zypper` 安装（3 分钟超时）。
3. 写入 `.new` 目录（`certs/acme` 从线上目录复制过来，不能被重建冲掉）→ 与线上目录交换（`.bak` 保底）。
4. `nginx -t -c /etc/lasitan/nginx/nginx.conf`，失败则回滚 `.bak`。
5. 已运行则 `nginx -s reload`，未运行则用我们的 conf 启动。
6. `Hash` 相同、进程在跑、且本轮没有新证书时跳过全部写盘。

**失败策略**：nginx 的任何错误只写进 `NginxStatus.error`，**不**让 WireGuard 的 revision 应用失败。坏站点不能把隧道拖下水。

**报错要取真原因**：`nginx -t` 的输出是两行——第一行 `nginx: [emerg] <真原因> in <文件>:<行>`，最后一行恒为 `nginx: configuration file ... test failed`。所以 `agent/nginx.go` 的 `nginxReason()` 优先回传含 `[emerg]/[alert]/[error]` 的行（去掉 `nginx:` 前缀），`testConfig()` / `reloadOrStart()` 报 `nginx -t: <真原因>`；只取最后一行会把唯一有用的信息丢掉，用户只能看到无信息量的 `exit status 1`。

**临时目录归自己**：主配置显式写 `client_body_temp_path` / `proxy_temp_path` / `fastcgi_temp_path` / `uwsgi_temp_path` / `scgi_temp_path` 到 `/etc/lasitan/nginx/tmp/*`，agent 在建树时先建好这些目录。发行版默认的 `/var/lib/nginx/...` 属于包管理器，nginx 启动时要 chown 给 worker 用户，agent 没 root 时必然失败。

**worker 用户随宿主能力降级**：即使是 root，也有宿主（容器、某些挂载）拒绝 chown 到别人的 uid，`nginx -t` 就报 `chown("/etc/lasitan/nginx/tmp/client_body", 65534) failed (1: Operation not permitted)` 并整份拒收。所以 agent 在写主配置前先试一次 chown 探测（`workerDirective()`）：能 chown 就不动，保持发行版默认的 worker 用户（最小权限）；不能 chown 就注入一行 `user <当前用户>;`（root 运行即 `user root;`），让 worker 与目录属主一致，chown 变成内核直接放行的 no-op。`user` 指令只在 nginx 以 root 启动时合法，因此探测还要确认自己是 root、有免密 sudo，或面板已经下发过密码。探测对象是**正在搭的 `.new` 树里的同一个临时目录**：首次安装时线上树还不存在，早期版本遇到「目录不存在」会误判成「chown 没问题」，于是不写 `user`，装完立刻踩回这个错误。`nobody` 查不到时按 nginx 的编译默认值 65534 探测。

**另一层兜底**：探测看不穿所有构建（worker 用户既不叫 `nobody` 也可能是别的 uid）。因此 `testConfigHealing()` 在 `nginx -t` 因 `chown(...) Operation not permitted` 失败时，改写线上主配置硬写一行 `user <当前用户>;` 再测一次；只有这两个关键字同时命中才走这条路，别的原因（upstream 缺失、server_name 非法）仍然按原样报错。

**单个站点被拒不能拖垮全站**：`nginx -t` 是整棵树一把验，任何一处 `[emerg]` 都会让纳管实例起不来，所有站点一起消失。所以 `writeTree` 在校验失败后先跑 `quarantineBadSites()`：把 `sites/*.conf` 逐个挪到 `sites.off/` 再重测，挪掉哪个能过就把它留在外面，其余原样放回，最多 8 轮，最终能留下来的站点继续对外服务。被拒的站点名与真实原因写进 `NginxStatus.siteError`，面板在该卡片下直接显示（例如 `sy40tfr: unknown directive "grpc_pass"`）。下一轮配置变化时整棵树重建，被拒的站点会自动重试。

**已知会让 `nginx -t` 报 `[emerg]` 的来源，逐项对应处理**：

| 报错 | 触发条件 | 现在的处理 |
| --- | --- | --- |
| `chown(...) failed (1: Operation not permitted)` | 宿主拒绝把临时目录 chown 给 worker 用户 | `workerDirective()` 探测后写 `user <当前用户>;`；`testConfigHealing()` 再兜一层 |
| `host not found in upstream "x"` | 站点引用的上游名在本机解析不了，或老配置的 `upstream` 没搬过来 | 自动搬 `upstream` 到 `imported/00-shared.conf`；仍失败则该文件进 `imported.off/` 或被 `quarantineBadSites` 隔离 |
| `invalid server_name "…"` | `server_name` 含非 ASCII、空格、通配位置非法 | `ValidateServerName()` 只放行 `[A-Za-z0-9.*_~-]`，最多 20 个名字；面板同步标红 |
| `invalid value "TLSv1.9"` | `ssl_protocols` 写了 nginx 不认的值 | `validateProtocols()` 白名单：`SSLv2/SSLv3/TLSv1/TLSv1.1/TLSv1.2/TLSv1.3` |
| `invalid value "12"` | `gzip_comp_level` 超出 1..9 | `validateHTTP()` 限定 1..9 |
| `invalid value "99999h"` | 超时数值换算成毫秒后溢出 32 位 | `checkTimeout()` 校验形状并限制总毫秒数 |
| `unknown directive "grpc_pass"` | nginx 版本早于 1.13.10，或编译时没带 grpc 模块 | 主控无法预知版本，由 `quarantineBadSites` 隔离该站点，面板显示原因 |
| `cannot load certificate ... No such file or directory` | 站点挂了证书但文件没落地（证书库空 PEM、ACME 首签失败） | ACME 站点先写自签占位证书；仍缺文件则由 `quarantineBadSites` 隔离该站点 |
| `duplicate ... directive` | 同一 block 里写了两次同一指令（WS 与 HTTP 超时曾撞车） | 渲染时 WS 超时覆盖 HTTP 超时，每条指令只写一次 |
| `"server" directive is not allowed here` | ACME catch-all 被写到 `http{}` 之外 | catch-all 固定在 `http{}` 内渲染 |
| 同一端口两个 `default_server` | 老配置自带 `default_server`，与纳管默认 server 撞车 | 导入时剥掉 `listen` 上的 `default_server` |
| `duplicate upstream` | 老站点的 `upstream` 名与纳管站点重名 | `00-shared.conf` 按名字去重，重名的整份不进 imported |
| 站点文件互相覆盖 | 两个站点 id 净化后同名，后者覆盖前者 | `ValidateNginxConfig()` 用 `NginxFileName()` 做去重校验，直接拒绝保存 |
| `open() ... failed (2: No such file or directory)` | 老配置里 `include` 了不存在的文件 | 该文件进 `imported.off/`，状态里给出原因 |

**权限前置**：安装软件包、写 `/etc/lasitan`、绑 80/443、chown 临时目录都需要 root。`ensurePrivilege()` 在协调一开始就判断：root 直接用；非 root 但有免密 `sudo -n` 就走 sudo（`agent/nginx_priv_unix.go`）；两者都不行直接报「需要 root 权限」，而不是让 apt 回 `exit status 100`、nginx 回 `chown ... not permitted` 这种看起来无关的现象。

**面板内提权**：报「需要 root 权限」时，面板会显示密码输入与「提权」按钮。`POST /api/nginx/sudo` 把密码通过控制帧 `TypeSudo` 直发那一张卡片（不落库、不写日志）。agent 的处理分三步：

1. **验密码**：用 `sudo -S -p "" true` 真跑一条命令，而不是 `sudo -v`。`-v` 只写时间戳缓存，在按 tty 记账的机器上会「校验通过、后续命令全失败」。失败原因按 sudo 自己的话翻成一句短的：密码错误 / 账号没有 sudo 权限 / sudo 需要终端，不再一律报「密码错误」。
2. **留住权限**：写 `/etc/sudoers.d/lasitan-cluster`（先用 `visudo -cf` 校验，避免一行写坏把整台机器的 sudo 弄废），内容是当前账号 `NOPASSWD: ALL` 加 `!requiretty`。这份东西只给权限，密码本身不落任何地方。之后 `sudo -n` 直接可用，重启也能自己爬回 root。
3. **换成 root 进程**：nginx 纳管要直接写 `/etc/lasitan`、chown 临时目录、绑 80，不只是跑几条 sudo 命令，所以进程本身必须是 root。托管在 systemd 下就 `systemctl restart <当前单元>`（单元不带 `User=`，重启回来即 root，由服务管理器负责先停后起，不会和设备抢）；手工前台启动就 `sudo` 起一份自己的 root 副本，旧进程退出，副本延迟两秒再建设备与实例锁，避免抢 TUN 与锁文件。

重启后新进程照常连主控，主控在握手应答后立即下发该卡片的配置，所以安装会自动继续，不需要再点一次「安装」。若某一步做不到（容器里没有 systemd、sudoers 目录被挂只读），agent 退回「只对单条命令提权」的老路径并就地重试，面板会照常显示状态。

**单元必须以 root 运行**：`user` 单元或带 `User=` 的单元重启回来仍是普通用户，此时面板会再次报「需要 root 权限」，需要把 agent 改成系统服务运行。

关闭/移除时 Agent 停止我们的实例、把目录改名为 `nginx.disabled`，不会 `rm` 掉现场；如果这台机器原本自带 nginx，还会把端口交回给系统服务（`systemctl start nginx` 等），并恢复它的开机自启动。

**开机自启动的归属**：接管时 `stopForeignNginx()` 会顺手 `systemctl disable nginx`，否则重启后发行版单元先抢到 :80/:443，我们的实例起不来，两套配置还会交替生效。这一步写成 `/etc/lasitan/nginx.unit-disabled` 标记（放在树外，因为停用时整棵树会被改名成 `nginx.disabled`）。退出纳管时 `startForeignNginx()` 先 `enable nginx` 再启动，标记随之删除；只有我们禁用过的单元才会被恢复，操作员自己禁用的不会被我们擅自打开。

## 5.1 接管机器上已有的 nginx

「已装过 nginx 的机器也能点安装」——这时不是重装一份，而是**接管**，因为端口和站点都已经有人在用。流程（`agent/nginx_adopt.go`）：

1. **认出它**：`detectForeignConfig()` 在 `/etc/nginx`、`/usr/local/nginx/conf`、`/usr/local/etc/nginx`、`/opt/homebrew/etc/nginx` 等位置找 `nginx.conf`，命中即视为「机器自带」。`/etc/lasitan/nginx` 永远不在候选里，所以不会把自己当外人。
2. **同步原有配置**：只收 nginx 真正加载的文件——`conf.d/*.conf`、`sites-enabled/*`（symlink 会解析去重）、`vhosts/*.conf`，外加主配置里**内联**的 `server{}` 块（`core.ExtractServerBlocks` 按大括号层级提取，`http{}` 之外的 `stream{}` 里的 `server` 不会被误抓）。`sites-available` 不算：那里面是没启用的站点，导进来等于替人打开。
3. **导入即属本项目**：复制到 `/etc/lasitan/nginx/imported/<文件名>-<key 哈希前 6 位>.conf`，字节不变，只做三件事——去掉 `listen` 上的 `default_server`（默认 server 归纳管配置，两份默认会让 `nginx -t` 直接拒绝整棵树），丢掉 `*_temp_path`（它指向发行版自己的 `/var/lib/nginx`，nginx 启动时要把它 chown 给 worker 用户，没权限就报 `chown(...) failed (1: Operation not permitted)` 整份拒绝；纳管主配置已把临时目录设在自己的树里），丢掉发行版自带的欢迎页（`default` + `server_name _`）。
4. **把上游名一起搬过来**：老站点的 `proxy_pass http://lightsail_backend` 依赖 http 级的 `upstream` 块，而这些块常在主配置的 `http{}` 里内联（或落在别的 `*.conf`）。`imported/00-shared.conf` 汇总 `upstream` / `map` / `geo` 块与 `log_format`、`limit_*_zone`、`*_cache_path` 这些可被引用的 http 级定义，按名字去重（site 文件里已经定义的不会重复搬，重名 upstream 会整份拒绝），文件名以 `00-` 开头保证先于站点加载。缺了这一步 nginx 会报 `host not found in upstream "<名字>"`。
5. **让出端口**：`systemctl stop nginx` → `service nginx stop` → `rc-service nginx stop` → `/etc/init.d/nginx stop`，都不行就按 pid 文件发 SIGTERM。停不下来就报错，而不是假装成功。
5.1. **启动前再抢一次端口**：老实例可能在「停掉」与「启动」之间被 `Restart=always` 拉回来，也可能它的 pid 文件已经丢了，于是 `pidRunning()` 判死、`:80` 其实还被占着，此时启动会报 `bind() to 0.0.0.0:80 failed (98: Address already in use)`。`agent/nginx_port.go` 会按 nginx 报错里的端口号查出监听者：是 nginx 就按 `systemctl stop nginx` 加 master 的 SIGTERM/SIGKILL 收掉，等端口空出来后**再启动一次**；不是 nginx 则不动它，直接把「80 端口被 xxx 占用」并入错误上报，交由现场处理。
6. **一起加载**：生成的 `nginx.conf` 里多一行 `include /etc/lasitan/nginx/imported/*.conf;`，于是老站点继续对外服务，只是进程换成了纳管实例。
7. **按文件兜底**：万一某个接管文件真和纳管站点冲突（语法错误、遗留端口），`nginx -t` 失败后会**逐个**把 imported 里的文件挪走再验：挪掉哪个能过，就把哪个留在 `imported.off/`，其余原样放回。只牺牲真正有问题的那几个文件，状态里写明 `importError` 与每个文件的 `rejected`，不会因为一个坏文件让整台卡片没有 nginx。
8. **记住谁被接管**：`/etc/lasitan/nginx/.adopted` 记下原配置目录，停用纳管时用它把系统 nginx 重新拉起来。
9. **改完源文件再保存一次即可再同步**：`imported` 目录每次协调都会按源文件签名重写，源文件删掉则对应文件也被清掉。文件名取「源文件名 + 源 key 的哈希」，所以增删别的文件不会让剩下的文件改名。
10. **删除留在本项目**：面板上「原有配置」每行可删。删除记在卡片配置的 `importDeleted` 里（普通文件记绝对源路径，`nginx.conf` 里的内联 `server{}` 块记 `<路径>#<第几块>`），Agent 每次导入都会跳过这些 key，不会因为源文件还在又被导回来。删除本身也参与 `DesiredNginx.Hash`，所以只删一个接管站点也能触发一次重写与 reload。

界面上体现为：安装列表里这种卡片带 `已有` 徽标（`status.foreignFrom`），已纳管的卡片也能再勾一次（=重新下发）；卡片配置页不设单独的「原有配置」区，接管的站点默认并入「网站列表」，与自建站点同列显示 `server_name`、端口、目标地址，各带一个删除按钮，卡片树里的站点数也把两者合计。

启用纳管**不会**替操作员生成默认站点：站点列表初始为空，新增站点也从空 `server_name` 开始。以前那种「用卡片 IP 或卡片名兜个默认站点」的做法会产出没人要的 IP 站点，且卡片名通常是中文，`server_name "嘿华-开发"` 会被 nginx 直接拒绝（`invalid server_name`）。现在站点名必须由操作员填真实域名，名称非法时面板在表单上就地报错，不再静默改写。

## 6. 状态回传

- Agent 在握手后立刻上报一次（`probeNginxStatus()`，含从磁盘扫描到的 ACME 证书与已接管文件），所以没纳管的卡片也能显示「是否已装」，且证书库能自动补齐。
- 每次 nginx 协调完成后再报一次：`installed / version / running / managed / appliedHash / error / certs[] / adoptedFrom / foreignFrom / imported[] / importError`。
- 通道：`wire.TypeNginxStatus`；Master 在内存里按 nodeID 缓存状态，并把 `certs[]` upsert 进证书库（`source=acme`，按「卡片 + 主域名」去重）。

## 7. API

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/nginx` | `{nodes:[{id,name,cluster,address,listenPort,online,disabled,mother,nginx,status}], certs:[...], acme:{enabled,email,directoryUrl,renewBeforeDays,challenge,dnsZone,dnsProvider,dnsListen,dnsNs,dnsNsIp,dnsReady,wildcard}, dns:{zone,listen,ns,nsIp,running,error,records:[{name,value,expires}]}, certGroups:[{base,domains,cname,cnameTarget,sites:[{nodeId,nodeName,siteId,name,tls,auto}]}]}`；`dnsToken` 永不回传，`dns` 只在策略指向 Master 内置 DNS 时出现。`certGroups` 是证书页的行：一个根域名一行，`cname`/`cnameTarget` 是该域名要发布的校验 CNAME（DNS-01 时给出，其余为空），`sites` 标出哪些站点还没开 TLS 或自动证书 |
| PUT | `/api/nginx/node?id=` | 写入该卡片配置并 `pushAll()`；`{enabled:false}` = 停止并清理 |
| PUT | `/api/nginx/acme` | 写入全局 ACME 策略，`NormalizeNginxAcme` 校验后落库、按新策略启停内置 DNS 并 `pushAll()`，返回整份视图；`dnsToken` 留空表示沿用已存的 |
| GET | `/api/acme/dns` | Master 内置 DNS 的状态（同上 `dns` 字段）；只给管理员 |
| POST | `/api/acme/dns/txt` | 卡片发布一条校验记录，body `{name,value}`；鉴权用卡片自己的节点 token（Bearer），名字必须落在委派区内 |
| DELETE | `/api/acme/dns/txt?name=&value=` | 卡片删除自己发布的那一条，只删同名的这一个值 |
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
- 接管来的文件是只读的：面板列出 `server_name`、端口、目标地址，但不解析成可编辑的站点模型（手写配置里的 `map`、`if`、`rewrite`、`upstream` 无法无损往返）。要改就改原文件，或删掉原文件后在面板里重建站点。
- 接管时系统 nginx 服务会被停掉，但**不会被 disable**：重启后它可能又自启并抢端口，所以每次协调都会再确认一次它没在跑。想彻底避免就把该服务 `systemctl disable nginx`。
- `Merge` 编辑（`PUT /api/mesh`）不会丢 nginx：`PreserveServerFields` 在字段缺失时保留原值。
- 自动证书要求域名能被签发：HTTP-01 需要域名解析到该卡片且 `:80` 可达；泛域名、以及 `http` 策略下的通配 `server_name` 只能用 DNS-01。IP 与不含点的名字不会进证书页，CA 也不会为其签发。
- `dnsProvider: master` 时**现场还要两件事**：上级域把委派区 NS 指向 `dnsNs`/`dnsNsIp`，以及 Master 的 UDP/TCP 53 对公网可达。面板只能显示这两个值，不能替注册商改记录；53 被占时状态里会给出失败原因。
- 内置 DNS 是极小实现：只答 SOA/NS/glue A 与 TXT，不转发、不做递归、不支持 DNSSEC 与动态更新；它只服务 ACME 委派区，不是通用递归解析器。
- 证书页按根域名分组：同一根域名下的站点共用一张证书。若两个站点把不同根域名的名字写在同一个 `server_name` 里，多出来的名字会作为 SAN 追加到主站点的证书上，数量上限沿用每站点 20 个名字。