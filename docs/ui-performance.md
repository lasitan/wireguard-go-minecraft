# Lasitan-Cluster 前端性能改造：函数级实现说明

> 作用域：`src/web/src`（React 19 + 原生 SVG 拓扑图）。
> 本文是实现说明书，不是待办清单：每一项都写明**文件:函数**、现状代价、目标写法与验收口径。
> 读完本文即可直接动手，不需要再通读全仓库；但改动前请先读 `docs/ui-design.md`，视觉与交互规则不能因为性能改造被破坏。
> 对应的粗粒度条目见 `TODO.md` 第 4 项。

---

## 0. 一句话结论

当前卡顿的主因**不是** SVG 太重，而是「**单一可变 `state` + 单一订阅 + 单根组件**」导致的**每帧全树重渲染 + 每帧全量重算几何与寻路**。真正需要 C/WASM 的只有 `PcbRouter` 里的栅格 A*（约占 30–50% 的引擎耗时）。所以顺序必须是：**先拆渲染与缓存派生值（P-01…P-08）→ 再重写路由（P-09…P-12）→ 最后才考虑 wasm**。反过来做，wasm 只会把 10% 的耗时优化掉，而每帧仍在做 90% 的无用功。

---

## 1. 先度量，再动手

### 1.1 基准场景（固定这三组，别用随手点两下当基准）

| 场景 | 数据 | 操作 |
| --- | --- | --- |
| S1 小 | 12 节点 / 8 链接 / 2 子网 / 1 集群 | 拖动一张卡片连续 3 秒 |
| S2 中 | 40 节点 / 60 链接 / 4 子网 / 3 母卡栈 | 拖动母卡（4 个子卡跟随）连续 3 秒 |
| S3 大 | 100 节点 / 180 链接 / 8 子网 | 平移画布 + 滚轮缩放各 3 秒，然后松手等待寻路收敛 |

`src/web/src/core/demoData.ts` 已有 demo 数据入口，建议新增一个 `demoScale(n)` 生成器专门产这三档（不要手改 demo 常量，会让别人复现不了）。

### 1.2 三个必测指标

1. **帧时间 P95 / 最长帧**：`PerformanceObserver({entryTypes:["longtask"]})` + 自建 rAF 采样器，输出每帧 `Δt`。
2. **单次 `BuildEdgeGraph` 耗时**：在 `BuildEdgeGraph` 入口/出口 `performance.mark` + `measure`，区分 `fast=true` 与路由路径。
3. **路由耗时**：`pcbRoute.worker.ts` 内 `performance.now()` 包住 `routePcbBundle`，随 `RouteResult` 一起 `postMessage` 回主线程（只用于调试面板，不进生产 UI）。

### 1.3 目标线（达标即停，不要无限优化）

- S1/S2 拖拽期间：无 `longtask`（>50ms），帧时间 P95 ≤ 8ms（120Hz 设备）/ ≤ 12ms（60Hz）。
- S2 松手后寻路收敛 ≤ 60ms；S3 ≤ 150ms。
- 首屏 `warmEdgeGraph()`（`topology/BuildEdgeGraph.ts:277`）超时 800ms 内完成，不得因改造变慢。

---

## 2. 现状：一帧到底做了什么

`notify()`（`core/state.ts:80`，rAF 合并）→ `AppRoot` 的 `useReducer` `bump`（`pages/app/AppRoot.tsx:13`）→ **整棵组件树重渲染** → `TopologyPage` 函数体内同步执行：

```
TopologyPage()                                  pages/topology/TopologyPage.tsx:25
├─ syncPlacedNodes(mesh)                        topology/SyncPlacedNodes.ts:88
│   ├─ prune()                                  每次分配 Set + 遍历两个 Record
│   ├─ buildMagnetStacks(mesh)                  topology/MagnetStacks.ts:51   O(n²·L)
│   ├─ alignClusterRows()                       每帧 sort + 写 state
│   ├─ clusterRowShifts()                       每帧建 Map + 每集群算两次 stackColumnX
│   └─ tweenPos() × n                           topology/PositionTween.ts:32  每节点一次，内部再 notify()
├─ ResolveIpConflicts(mesh)                     topology/ResolveIpConflicts.ts:17
├─ BuildEdgeGraph(mesh, placed, …)              topology/BuildEdgeGraph.ts:318
│   ├─ clusterReps / jointSides / magnetRailObstacles   三套 O(n²) 预处理
│   ├─ indirectPairs 双循环 O(n²)（每个 pair 再遍历邻居集合）
│   ├─ geometryKey()                            O((n+E) log) 字符串排序拼接
│   ├─ pending.sort()                           每条边两次 Math.hypot
│   └─ routePcbBundle() 或 postMessage          见 §6
├─ subnetZones(mesh, placed)                    topology/SubnetGroups.ts:68
│   ├─ nodeBounds() 每节点 → 可能 stackHitBounds（内部循环 slot 数）
│   └─ pruneZoneRects()                         遍历 + 可能 localStorage 同步写
└─ 渲染 <MeshEdges> <SubnetZones> <MagnetRails> <AgentNodes> <HubNode> <MagnetGhost>
```

`AgentNodes` 内每张卡还额外 `placed.find(...)`（`AgentNodes.tsx:36`）→ O(n²)。`SubnetZoneItem` 每次渲染调 `getSubnetLabel()` / `getZoneRect()`（读缓存，但每次 `Object.entries` 一遍）。

拖拽期间 `state.draggingId` 非空，`BuildEdgeGraph` 走 `fast` 分支（不寻路），但**上面的整条链仍然全跑**，包括 O(n²) 预处理、字符串 key、全量 SVG 重建。这就是「拖动像拖一张纸，纸后面跟着整栋楼」的由来。

---

## 3. 根因分级

| 级别 | 根因 | 影响 |
| --- | --- | --- |
| R1 | 单一可变 `state` + `AppRoot` 整体 `bump`，无选择器 | 所有 memo 失效；抽屉、底栏、图例跟着拖拽一起重渲染 |
| R2 | 派生几何/图论在 **render 函数体内** 同步重算，无缓存、无脏标记 | 每帧 O(n²) + 字符串分配，GC 压力大 |
| R3 | 高频值（拖拽坐标、tween、相机）走 React state 通道 | 每帧 reconcile 整个 SVG，属性 diff + 文本重排 |
| R4 | PcbRouter 栅格化 + A* 的常数过大（`Map`/`Set`/对象堆） | 路由 30–150ms，且一次 bundle 全量重算 |
| R5 | 装饰性合成层：`backdrop-filter` ×2、`stroke-dashoffset` 动画、每卡 `jitter` 动画 | GPU/合成线程排队，低端机直接掉帧 |

---

## 4. 逐函数改造清单

下面每项都可独立提交、独立验收。编号与 §8 的里程碑对应。

### P-01 拆 store：`core/state.ts`

**现状**：`state` 是模块级可变对象，`subscribe(fn)` 只通知「有变化」，`AppRoot` 用 `useReducer` 强制整树渲染。

**改法**（保持现有「直接改 `state.xxx` 再 `notify()`」的调用风格，改动面最小）：

1. 给 `state` 加一个 `version: number`，`notify()` 里 `state.version++`（仍在 rAF 内合并）。
2. 新增 `useSlice<T>(selector, isEqual?)`：
   ```ts
   export function useSlice<T>(sel: (s: AppState) => T, eq: (a: T, b: T) => boolean = Object.is): T
   ```
   内部用 `useSyncExternalStore(subscribe, () => sel(state), () => sel(state))`，并在 `getSnapshot` 外层缓存上一次 `sel` 结果（`useSyncExternalStore` 要求引用稳定，否则会无限重渲染）。
3. 把 `AppState` 按变化频率切成三块**字段命名空间**（不走嵌套对象，避免大面积改调用点）：
   - `mesh` / `meta` / `version` / `upgrades` / `presence` → 低频（秒级）
   - `camera` / `draggingId` / `draggingZone` / `magnetTarget` / `clusterTarget` / `displayPos` / `placed` → 高频（帧级）
   - `selectedId` / `drawerOpen` / `busy` / `err` / `live` → 交互级（事件级）
4. `AppRoot` 只在「登录态 / mesh 是否为空 / demo」三件事上订阅；`TopologyPage` 订阅高频块；`SettingsDrawer`、`BottomDock`、`EdgeLegend`、`UpdatePill` 各自订阅自己那几项。

**验收**：拖拽一张卡时，用 React Profiler 录制，`SettingsDrawer` / `BottomDock` / `AgentPanel` 的渲染次数应为 0。

### P-02 `TopologyPage` 分层：结构层与动态层分离

**现状**：`TopologyPage.tsx:28-39` 用 `chrome` ref 冻结侧栏（`freezeChrome` hack），本身就是「重渲染太贵」的症状。

**改法**：

1. 删除 `chrome` ref hack，改成正常组件（P-01 生效后侧栏本来就不会重渲染）。
2. 把 SVG 拆成两组：
   - `<StaticLayer>`：`SubnetZones`、`MeshEdges` 的 path 集合、`HubNode` —— 只在 `mesh.revision`、`nodePositions` 版本、`stacks` 版本变化时重建。用 `React.memo` + 显式 `version` prop（不要传对象数组，传版本号 + 从 store 取数据）。
   - `<DynamicLayer>`：卡片 `transform`、`magnet-ghost`、`drag` 期间的连线 —— 拖拽时**绕开 React**：直接 `el.setAttribute("transform", ...)`（见 P-04）。
3. `state.placed` 不再在 render 内被赋值（现在 `SyncPlacedNodes.ts:129` 在 render 期写 `state.placed`，React 19 并发模式下这是隐患）：改为由 P-03 的派生函数返回，`state.placed` 只作为「最近一次计算的快照」在 `useMemo` 里同步写入，并加注释说明。

**验收**：静态层在拖拽期间的渲染次数为 0。

### P-03 派生值缓存：`syncPlacedNodes` / `ResolveIpConflicts` / `BuildEdgeGraph`

**现状**：全部每帧重算，且都是**纯函数**（除 `tweenPos` 与 `state` 写入），完全可以缓存。

**改法**：新增 `topology/DeriveCache.ts`，用「版本号 + 结构版本」做键，禁止用对象引用做键（mesh 每次 poll 都是新对象，引用比较必然 miss）：

```ts
// 建议的键结构
type DeriveKey = {
  revision: number;        // mesh.revision
  nodesSig: string;        // n.id + n.address + n.listenPort + n.cluster + n.disabled + lastSeen 的在线态
  posVer: number;          // nodePositions 版本，每次 setNodePosition 自增
  stacksVer: number;       // buildMagnetStacks 结果版本
  zoneDrag: string | null;
  dragging: string | null;
};
```

1. **`buildMagnetStacks`（`MagnetStacks.ts:51`）**：以 `revision + nodesSig` 缓存结果（返回同一 `MagnetStacks` 对象）。顺手把它内部的 O(n²) 修掉：
   - `attachedMothers`（`:10`）每节点都重建 `byId` Map → 提到外层建一次；
   - `servingMothers`（`:28`）里 `mesh.nodes.find(...)` 在循环内 → 换成 `byId.get`；
   - `homeMother`（`:39`）同样用 Map。
   目标：从 O(n²·L) 降到 O(n·L)。
2. **`syncPlacedNodes`（`SyncPlacedNodes.ts:88`）**：
   - `prune()`（`:19`）用 `Object.keys` 分配数组 → 改为 `for (const id in state.nodePositions)`，并只在 `nodes.length` 变化或 `placed` 里找不到该 id 时执行；
   - `alignClusterRows`（`:42`）每帧 `sort` + `schedulePersist` → 只在「集群成员变化 / 退出拖拽」时执行；
   - `clusterRowShifts`（`:67`）每帧为每个集群重建 Map → 并入上面的键缓存；
   - `tweenPos`（`PositionTween.ts:32`）在 render 内推进动画（见 P-06）。
3. **`ResolveIpConflicts`（`ResolveIpConflicts.ts:17`）**：键 = `nodesSig`，结果需**按引用复用**（Map），因为 `BuildEdgeGraph` 用它做 `conflicts.get` 且 `AgentNodes` 用它做 `conflicts.has`。
4. **`BuildEdgeGraph`（`BuildEdgeGraph.ts:318`）**：
   - 已存在 `cachedGeomKey` 短路（`:525`），但**它短路得太晚**：`pending` 的构造、`indirectPairs` 双循环、`geometryKey()` 全在短路之前。把顺序改成「先算轻量几何签名 → 命中则直接返回上次的边数组」；
   - 轻量签名不要拼整张字符串：给每个 `PlacedNode` 一个 `posTick`（`setNodePosition` 时自增），签名只包含 `revision + Σ posTick + stacksVer + 拖拽 id`，O(1) 拼装；
   - `indirectPairs`（`:361-379`）的双循环改成「按共同邻居分组」：对每个 hub（`links` 里的服务端节点）取其邻居列表，两两成对入 `Set`，复杂度从 O(n²·deg) 降到 O(Σ deg²)；
   - `pending.sort`（`:497`）的比较器每次 `Math.hypot` → 预计算 `len` 字段再排序；
   - `magnetRailObstacles`（`:36`）/`jointSides`（`:73`）各自 `members.sort` 两次 → 合并成一次 `byId` + 一次分组遍历。
5. **`subnetZones`（`SubnetGroups.ts:68`）**：以 `posVer + stacksVer + nodesSig` 缓存；`pruneZoneRects`（`ZoneLayoutStore.ts:90`）从「每次渲染」改为「只在 prefix 集合变化时」。

**验收**：S2 场景拖拽期间，`BuildEdgeGraph` 的 `performance.measure` 次数不变（每帧一次），但耗时 ≤ 0.5ms（当前预计 3–8ms）。

### P-04 拖拽直写 DOM：`useAgentDrag` / `useSubnetZoneDrag` / `useSubnetZoneResize`

**现状**：`onPointerMove` → `setNodePosition` → `notify()` → 全树重渲染。`setNodePosition`（`SyncPlacedNodes.ts:133`）还每次 `schedulePersistNodePositions()`（清/建 timer）＋`state.placed.find`。

**改法**：

1. 拖拽期间**不再改 React 状态**，只写 CSS transform：
   ```ts
   // useAgentDrag 内部
   d.el.setAttribute("transform", `translate(${x}, ${y})`);
   rig.sync(nodeId, x, y);   // 见下
   ```
   其中 `rig` 是新的 `topology/DragRig.ts`：
   - 维护 `dragging` 节点及其 stack 子卡、集群同行成员的 transform 目标；
   - 每帧用**同一个 rAF** 批量 `setAttribute`（不要在同一 pointermove 里连写多张卡，Safari 会逐次布局）；
   - `pointerup` 时才 `setNodePosition` 落库 + `notify()` 一次。
2. `state.draggingId` 只在**越过阈值那一刻**写一次（现在已经是这样，保持）；`magnetTarget` / `clusterTarget` 改为：命中发生变化时才写（当前每帧写、每帧 `notify`）。
3. `setNodePosition`（`SyncPlacedNodes.ts:133`）去掉 `state.placed.find`，改用 `placedIndex`（见 P-05）；`schedulePersistNodePositions` 改为「拖拽结束才调用」，拖动中不写存储。
4. `useSubnetZoneDrag.onPointerMove`（`:58`）同理：区域内所有根卡直接改 transform，`translateZoneRect` 改为纯内存增量（`ZoneLayoutStore` 的 `scheduleSave` 已有 280ms 防抖，保留），松手再 `notify()` + `flushZoneRects()`。
5. `useSubnetZoneResize` 与 `SettingsDrawer` 的 `onEdgeMove`（`SettingsDrawer.tsx:92`）都用 `setSize` → 整抽屉重渲染（含 `AgentPanel` + `TrafficChart`）。改为 `ref.style.width/height` 直写，松手再 `setSize` 一次。

**验收**：S1 拖拽期间 React Profiler 中 `AgentNodes` 渲染次数 = 0；帧时间 P95 ≤ 8ms。

### P-05 索引与空间查询：灭掉所有 `find` / `some` 内层循环

新增 `topology/PlacedIndex.ts`：

```ts
class PlacedIndex {
  byId: Map<string, PlacedNode>;
  grid: Map<number, string[]>;     // cellKey(64px) → node ids
  rebuild(placed: PlacedNode[]): void;
  query(x: number, y: number, r: number): PlacedNode[];   // 只用中心 3×3 cell 的候选
}
```

替换点：

- `AgentNodes.tsx:36` `placed.find(...)`（standby 查名）→ `byId.get`。
- `MagnetLayout.ts:97` `findClusterTarget` / `:122` `findMagnetTarget` → `grid.query` 先取候选（拖动点附近 1–2 个 cell），再走原有几何判定。当前每帧 O(n)，n=100 时 100×2 次判定 + 每次 `motherAnchor` 重算 `stackColumnX`。
- `SubnetGroups.ts:128` `hitPlacedNode`：`document.elementsFromPoint` + `closest` 会强制样式解析，且每 `pointerup` 调一次；改为 `PlacedIndex.query` 的纯几何命中（卡片矩形已知：`CARD_TOP/BOTTOM/HALF_W`），同时保留 `elementsFromPoint` 作为触摸设备兜底。
- `MagnetRails.tsx:52` 每帧 `new Map(placed.map(...))` → 复用 `PlacedIndex.byId`。

**验收**：n=100 时 `findMagnetTarget` 单次 ≤ 20µs（当前量级 200µs+）。

### P-06 补间动画移出 render：`PositionTween`

**现状**：`tweenPos`（`:32`）在 render 内被调用，内部 `notify()` 触发下一帧，`state.displayPos` 在 render 内被写；`isTweening()` 被 `TopologyPage` 调用以决定 `is-moving` 类。

**改法**：

1. `tweenPos` 拆成纯函数 `sampleTween(tw, now): Pt`（无副作用）+ 调度器 `TweenRunner`：
   - 维护 `Map<id, Tween>`，**一个** rAF 循环推进所有补间；
   - 每帧把结果写入 `DragRig` 的 transform 通道（同 P-04），而不是触发 React 渲染；
   - 补间全部结束后 `notify()` 一次，让最终 `placed` 落进 React。
2. `state.displayPos` 改为 `TweenRunner` 的内部状态，只在「补间结束 / 组件重挂载」时同步回 `state`。
3. `isTweening()` 改为读 runner 的 `active` 计数（O(1)），并加 `onIdle` 回调给 `TopologyPage` 切 `is-moving`（避免每帧读）。

**验收**：20 张卡同时吸附补间时，React 渲染次数 = 2（开始 + 结束）。

### P-07 卡片渲染：`AgentNodes` / `MeshEdges` / `MagnetRails`

**现状**：无 `memo`，每帧重建全部元素与字符串（`transform`、`d`、class 串、`jitterDelay` 哈希）。

**改法**：

1. `AgentCard` 用 `React.memo`，props 只传**原始值**：`id, x, y, name, ip, flags(位掩码), badge, index`。`flags` 用 bitmask（selected/conflict/online/disabled/mother/attached/hot/clustered）避免每帧新建 class 字符串；`jitterDelay` 结果按 id 缓存在模块级 `Map`。
2. `MeshEdges` 用 `memo`，props 为 `edgesVersion + edges`（`edges` 由 P-03 缓存后引用稳定）。`path` 的 `d` 已经是字符串，不需要再加工。
3. `MagnetRails` 的 `pcbStackRouteD` / `pcbStackRoutePoints`（`PcbRoute.ts:68/83`）对同一对坐标每帧重算两次 → 先在 `rails` 循环里算一次 `pts`，`d` 从 `pts` 生成（现在 `:61` 和 `:65` 各算一遍）。
4. 卡片底色用 `<rect>`（已经是），**不要**再加 `filter: drop-shadow`；选中态用现有 `node-card-ring`。
5. `fitText`（`AgentNodes.tsx:24`）对 CJK 是粗略截断，但它每帧跑 → 按 `(name, max)` 缓存。

**验收**：S3 拖拽时 `MeshEdges`/`MagnetRails` 渲染次数 = 0。

### P-08 合成层与动画预算

**现状**：`bottomDock.css:27` 与 `nginxTreePanel.css:16` 的 `backdrop-filter: blur(24px)` 压在**每秒都在重绘**的 SVG 之上；`topology.css:182-188` 三条 `stroke-dashoffset` 无限动画；`magnet.css:76,113`、`edgeLegend.css:106`、`topology.css:416`、各 panel 的 `infinite` 动画；`.node-wrap.is-jitter` 每卡一个浮动动画。

**改法**：

1. **拖拽/相机移动/补间期间**统一加 `.stage.is-moving`（已有），在 CSS 里把 `backdrop-filter` 降级为纯色高光（`background: rgba(255,255,255,0.72)`），松手恢复。别用 `filter: none` 的过渡，会闪。
2. 边的流动动画：保留但**默认关闭**，只在「无拖拽 + `prefers-reduced-motion: no-preference` + 边数 ≤ 60」时开启（用 `data-flow="on"` 挂在 `<g>` 上，避免逐条 path 判断）。
3. 卡片 `jitter` 浮动动画：直接删掉（`topology.css` `.node-wrap.is-jitter` 相关 keyframes 一起删）。它在 60 张卡时是纯负担，而且与 macOS 设计语言里「静止窗口」的语义冲突。
4. 所有常驻动画统一受一个开关：`document.documentElement.dataset.motion = "full" | "reduced"`，由「拖拽中 / 后台标签页 / 低端机（`navigator.hardwareConcurrency <= 4` 或 `navigator.deviceMemory <= 4`）」共同决定。
5. `drawer.css:13` 的 `will-change: transform` 只应在抽屉动画期间存在，动画结束移除（否则常驻一个合成层）。

**验收**：S3 场景 `chrome://tracing` 中合成线程不再持续产生 `RasterTask`；`Performance` 面板的 `Paint` 时间 ≤ 2ms/帧。

### P-09 `PcbRouter` 栅格化：`routePcbBundle`

**现状**（`PcbRouter.ts:102`）：

- `blockedCells` 用四层嵌套填：`for i × for j × for hard[]` → O(cells × obstacles)。`cell = 10`，S3 棋盘约 `(1200×720 + 2×margin)/10` ≈ 180×110 ≈ 2 万格，障碍 100+ → **200 万次 `pointInRect`**，这段本身就能吃掉 20–40ms。
- `reserved` / `blockedCells` 是 `Set<number>`，每个 `isBlocked` 调 2–3 次哈希查找。
- 每条请求都新建 `MinHeap` + `gScore: Map` + `parent: Map`，A* 里每次 push 一个对象字面量。

**改法**：

1. **换成类型化数组**（这是唯一必须做的重写）：
   ```ts
   const W = iMax + 1, H = jMax + 1;
   const blocked = new Uint8Array(W * H);
   const reserved = new Uint8Array(W * H);
   const gScore = new Float32Array(W * H).fill(Infinity);
   const parentDir = new Uint8Array(W * H);   // 记录从哪个方向来的，省 parent 表
   const closed = new Uint8Array(W * H);
   ```
   索引 `j * W + i`，删掉 `cellKey`/`unpackKey`（`:88/93`）。
2. **栅格化改为按矩形填充**，不要逐格测试：
   ```ts
   for (const r of hard) {
     const i0 = clamp(Math.ceil((r.minX - minX)/CELL)), i1 = clamp(Math.floor((r.maxX - minX)/CELL));
     const j0 = ..., j1 = ...;
     for (let j = j0; j <= j1; j++) blocked.fill(1, j*W + i0, j*W + i1 + 1);
   }
   ```
   复杂度从 O(cells × obstacles) 降到 O(Σ 障碍格数)。
3. **A* 用二叉堆存 `(f, idx)` 两个 Int32 数组**（不要对象；`MinHeap` 现在存对象，GC 压力大）。`TURN_COST = 0.35` 会引入「同一格不同方向」的状态——用 `closed` 的 4 位掩码按方向标记，避免重复扩展。
4. **增量**：一次 bundle 里，前面的路径通过 `reserved` 影响后面的路径，所以**同一 bundle 内必须串行**。但 bundle 之间可以增量化：
   - 记录每条边的 `endsKey`（已存在，`BuildEdgeGraph.ts:195`）与它占用的 cell 列表；
   - 新 bundle 与旧 bundle 做 diff：`endsKey` 未变的边**直接复用旧 `d`**，不参与 A*；只有变化/新增的边参与，且它们按「solid → gateway → dashed」顺序重排即可（顺序影响走线，但可接受）。
   - 目标：单卡拖拽松手时只重算 1–4 条边，而不是全部 180 条。
5. **`MAX_EXPAND = 250_000`**（`:24`）过大：S3 上一次失败会烧掉 250k 次扩展 × 每条边。改为按棋盘大小设上限 `min(250_000, W*H*2)`，并在 `unreachable` 时**直接回退 L 弯**（`pcbRouteD`），不要让 `outerDetour`（`:357`）跑 10 组候选 × 每组 1–3 段 A*。
6. **修剪搜索窗**：`astar` 的启发式是曼哈顿距离，没有边界约束。给每个请求算一个 bounding box（起点/终点外扩 `max(120, manhattan*0.5)`），搜索跳出该 box 就剪枝。这一条能把 A* 扩展数降一个量级。

**验收**：S3 冷启动 bundle 从「预计 80–150ms」降到 ≤ 30ms（Node 里用 `PcbRouter.test.ts` 的现有 fixture 直接跑基准）。

### P-10 Worker 通信：`pcbRoute.worker.ts` + `BuildEdgeGraph.requestRoute`

**现状**：每次路由 `postMessage` 一个 `{key, requests, obstacles: [id, Rect][], master}`，全部走结构化克隆；`obstacles` 是 `Map` 展开成数组（`BuildEdgeGraph.ts:541`），100 个节点时每次克隆上百个小对象 + 数组。

**改法**：

1. 障碍与请求改成**扁平的 `Float64Array` / `Int32Array`**（`obstacles: Float64Array(4n)`，`requests: Float64Array(6n)`），`transfer` 而非克隆。
2. 结果只回 `paths: [id, d][]`（已经如此），但 `d` 字符串本身是大头：可改为回**点数组**（`Float32Array` + 偏移表），在主线程拼 `d`，或干脆直接由 worker 返回 `d` 但把 `d` 精度从默认小数降到 `toFixed(1)`（当前 `pathDFromPoints` 输出全精度浮点，字符串长度是 `toFixed(1)` 的 3–4 倍）。
3. `requestRoute`（`:251`）已有「一次在飞、最新排队」逻辑（对），但如果用户连续拖拽 30 帧，排队的 job 每帧都被替换 → 每帧都克隆一次。改为：**排队期间不构造 payload**，只在真正 `startJob` 时序列化。
4. 长期（P-12）改用 `SharedArrayBuffer` + `Atomics`，见 §7。

**验收**：`postMessage` 的结构化克隆时间在 S3 下 ≤ 1ms（用 `Performance.measure` 夹住 `postMessage`）。

### P-11 抽屉与面板：`SettingsDrawer` / `AgentPanel` / `TrafficChart` / `useNodeStats`

**现状**：

- `DrawerBody`（`SettingsDrawer.tsx:135`）每次渲染都 `ResolveIpConflicts(state.mesh)`（`:143`）——又算一遍。
- `TrafficChart.onMove`（`:37`）每个 `pointermove` 触发 `setHover` → 重算 4 条 `path`（`pathFor` 拼字符串）+ 4 个 `vectorEffect` 元素。
- `useNodeStats` 每 2s 用新对象 `setStats` → 整面板（含 `OverviewTab` 的 `AnimatedNumber`）重渲染。
- `AnimatedNumber` 每帧 `setState` 走 React。

**改法**：

1. `DrawerBody` 的 conflicts 从 `useSlice` 取（P-01 后的缓存值），不要现算。
2. `TrafficChart`：`max` 与两条 `path` 的 `d` 用 `useMemo`（依赖 `points`、`step`）；`hover` 只控制一个绝对定位的游标 + tooltip，**不要**让它参与 path 计算。`onMove` 用 `getBoundingClientRect` 缓存（`pointerenter` 时取一次，`scroll`/`resize` 时失效）。
3. `useNodeStats`：stats 到达时做浅比较，相同则跳过 `setState`；`AnimatedNumber` 改用 `ref` + `rAF` 直写 `textContent`，或干脆去掉动画（macOS 的数字变化本来就不该做 300ms 滚动）。
4. `OverviewTab` 的 `MotherTransportSection` / `ForwardsTab` 等重表单，用 `React.memo` 并把 `stats` 的必要字段拆成原始值传入。

**验收**：面板打开时拖拽画布，`AgentPanel` 渲染次数 = 0；`TrafficChart` 悬停时组件渲染次数 ≤ 2/秒（现在每 pointermove 一次）。

### P-12 相机与坐标：`CameraController` / `CameraGestures` / `SvgCoords`

**现状**：

- `applyCamera`（`CameraController.ts:23`）每次 `document.querySelector(".mesh-svg")`；`readSvgCamera`（`:13`）每次 `getAttribute` + `split` + `Number`。
- `clientToSvg`（`SvgCoords.ts:2`）每次 `createSVGPoint` + `getScreenCTM().inverse()`——`getScreenCTM` 会强制样式/布局同步，在 `pointermove` 里每帧调 1–2 次是明确的强制同步布局（layout thrashing）。
- `syncViewportAspect` 里有 `clientWidth/clientHeight` 读取（`CameraGestures.ts:50`），在 `ResizeObserver` 里触发，还好；但 `zoomCameraAtClient` 里又读一次。

**改法**：

1. 缓存 SVG 引用（模块级 `let svgEl`，`useCameraGestures` 挂载时注入）。
2. 相机状态只保留在 `state.camera`，`applyCamera` 直接写 `svgEl.setAttribute("viewBox", ...)`，并**不再**回读 DOM。`readSvgCamera` 只在首次挂载时读一次。
3. `clientToSvg` 改为「缓存逆矩阵」：`viewBox` 变化 / 元素尺寸变化时重算 `getScreenCTM().inverse()` 存进变量，`pointermove` 里只做 `matrixTransform`（纯算术，无布局）。缩放/平移本身会改矩阵，所以在 `applyCamera` 里顺手更新矩阵。
4. 指针移动用 `e.getCoalescedEvents()` 取最后一个点（Safari 支持），避免一帧多次处理。
5. `wheel` 的 `zoomCameraAtClient` 用同一份矩阵，节流到 rAF（现在每个 wheel 事件都同步改 viewBox）。

**验收**：`Performance` 面板拖拽期间不再出现 `Layout` 或 `Recalculate Style` 长条（当前应有大量来自 `getScreenCTM`）。

### P-13 `LiveSocket.applyPresence` 与轮询

**现状**：`applyPresence`（`LiveSocket.ts:159`）每次心跳重建整个 `presence` 对象，并 `for node of mesh.nodes` 写 `lastSeen`（**原地改 mesh**），只有在在线态翻转时才 `notify()`（这点是对的）。

**改法**：

1. `presence` 改为增量 `Map`，只替换变化的条目（心跳每秒一次，100 节点 = 100 个新对象/秒，可接受，但更好的是复用对象）。
2. `lastSeen` 的写入改为「不写进 mesh」，`isOnline(node)` 改成 `isOnline(nodeId)` 从 `presence` 读（`utils/isOnline.ts` 加重载）。这样 mesh 不再被高频突变，`nodesSig` 缓存（P-03）的命中率从 0 变成 100%。
3. `state.presence` 的订阅用 `useSlice` 且只暴露「在线节点 id 集合」的版本号，避免每次心跳都让订阅者收到新对象。

**验收**：S3 空闲时（无操作），React 渲染次数 ≤ 1/秒（在线态不翻转时）。

---

## 5. 目标结构（改造完成后长什么样）

```
core/state.ts          state(可变) + version + useSlice()
core/DeriveCache.ts    按版本键缓存：stacks / placed / conflicts / edges / zones
topology/DragRig.ts    拖拽期直写 transform 的批量通道（单 rAF）
topology/TweenRunner.ts 补间推进（单 rAF，结果走 DragRig）
topology/PlacedIndex.ts id→node + 64px 网格空间索引
topology/PcbRouter.ts  类型化数组 + 矩形填充 + 增量 bundle
pages/topology/TopologyPage.tsx
  <StaticLayer/>   memo —— edges / zones / hub
  <DynamicLayer/>  memo —— cards（拖拽时由 DragRig 改写，React 不参与）
  <ChromeLayer/>   抽屉 / 底栏 / 图例（各自 useSlice）
```

三条硬规则：

1. **render 期禁止副作用**：不写 `state.*`、不调 `notify()`、不读 DOM 尺寸。
2. **帧级数据不进 React**：位置、相机、hover、拖拽高亮，走 `DragRig` / 直写属性。
3. **派生值必须有键**：任何 O(n) 以上的计算都必须有 `DeriveCache` 键，且键是「版本号 + 短签名」，不是对象引用。

---

## 6. 路由引擎重写细节（P-09 展开）

### 6.1 数据结构

```ts
// 棋盘
type Board = {
  minX: number; minY: number; cell: number;
  W: number; H: number;
  blocked: Uint8Array;    // 1 = 障碍
  reserved: Uint8Array;   // 1 = 已被先前走线占用
  g: Float32Array;        // A* g 值，按需 reset（用 version 数组避免 fill）
  gVer: Int32Array;
  parent: Int32Array;     // 父格索引
  closed: Uint8Array;     // 4 位方向掩码
};
```

### 6.2 算法步骤

1. 计算 bounding box（障碍 ∪ 端点）→ 加 margin（当前 `max(CELL*48, VIEW.w*0.35)`，改为 `max(CELL*24, VIEW.w*0.2)`，S3 下棋盘从 180×110 降到 ~130×90）。
2. `blocked` 按矩形 `fill`。
3. 请求按 `solid → gateway → dashed` 排序（已有 `rank`，`BuildEdgeGraph.ts:496`），长度降序。
4. 每条请求：`snapPort` → A*（带 bounding box 剪枝）→ 失败回退「L 弯 + 走廊检测」（`corridorFree`，`:197`）→ 再失败 `pcbRouteD`。
5. 成功的路径写 `reserved`（含 `CLEAR=8` 的 halo，按 cell 膨胀 1 格）。
6. `d` 输出 `toFixed(1)`。

### 6.3 增量 bundle

```ts
type CachedTrace = { ends: string; d: string; cells: Int32Array };
const traceCache = new Map<string, CachedTrace>();   // key = edge id

routeIncremental(requests, obstacles, master) {
  const dirty = requests.filter(r => traceCache.get(r.id)?.ends !== endsKey(r));
  if (dirty.length === 0) return cachedPaths;         // 常见情况：只选中/悬停变化
  // 1) 先把未变路径的 cells 重新标记 reserved（保证新路径绕开它们）
  // 2) 只对 dirty 跑 A*
  // 3) 替换 traceCache 条目
}
```

这条是**收益最大的一条**：用户拖一张卡松手，理想情况只重算该卡的 1–3 条边。

---

## 7. C / WASM 边界（只在 P-09 达标仍不够时做）

### 7.1 值得迁到 wasm 的

| 模块 | 现状 | 期望 |
| --- | --- | --- |
| `routePcbBundle` 的 A* bundle | JS 数组/Map，30–150ms（S3） | wasm 线性内存，5–20ms |
| `PcbRouter` 的栅格化（`blocked` fill） | 逐矩形 `fill`（P-09 后已可接受） | 不必迁 |
| `BuildEdgeGraph` 的几何预处理 | O(n²) 但 n ≤ 数百 | 不必迁 |
| 布局/稳定排序 | 无热点 | 不必迁 |

结论：**只有 A* 值得**。DOM/SVG 渲染、事件分发、存储读写绝对不要迁（跨边界调用成本远高于收益）。

### 7.2 接口草案（wasm-bindgen 或 emscripten 均可）

```c
// 线性内存布局：调用方在 JS 侧写入，指针传入
typedef struct { float x1, y1, x2, y2, id; } Req;      // id 用作索引
typedef struct { float minX, minY, maxX, maxY; } Rect;

// 返回：offsets[] (n+1) + pts[] (x,y 每点 8 字节)，JS 侧拼 d
int route_bundle(const Req* reqs, int n,
                 const Rect* obs, int nobs,
                 Rect master, float cell_px,
                 float* out_pts, int out_cap,
                 int* out_offsets, int* out_lens);
```

- 内存：`WebAssembly.Memory` 只分配一次（按 S3 上限 `W*H ≤ 300×200` 预留），grow 策略固定，避免每次调用重建。
- 线程：**不启用** wasm threads（Safari 上 `SharedArrayBuffer` 需要 COOP/COEP，Master 的静态文件头不一定有；先做单线程 + Worker）。
- 回退：`if (!wasmReady) return routePcbBundle(...)`，两条路径用同一批 fixture（`PcbRouter.test.ts`）做等价性测试（允许 `d` 不完全一致，但要求「不穿障碍、不交叉、长度不劣化 > 5%」）。
- 构建：`wasm/` 目录 + `package.json` 脚本 `wasm:build`（`emcc -O3 -sMODULARIZE=1 -sALLOW_MEMORY_GROWTH=0 --no-entry`），产物 `src/wasm/pcb_route.wasm` + `.d.ts`；`vite` 用 `?url` 引。

### 7.3 决策门槛

**不要**一上来就写 wasm。先在 P-09 完成后测 S3：若 bundle 已 ≤ 30ms 且拖拽 P95 ≤ 12ms，就停手。wasm 只在「S3 路由仍 > 50ms」或「节点数要到 300+」时才启动。

---

## 8. 实施顺序（每个里程碑可独立合并）

| 里程碑 | 内容 | 预期收益 | 风险 |
| --- | --- | --- | --- |
| **M1 止血** | P-04（拖拽直写）、P-08（关常驻动画/降级模糊）、P-11.2（图表 memo） | 拖拽帧时间降 50–70%，改动局部 | 低 |
| **M2 拆渲染** | P-01（`useSlice`）、P-02（静态/动态层）、P-07（memo + bitmask） | 空闲与拖拽的全树渲染消失 | 中（要理清 `state` 写入点） |
| **M3 缓存派生** | P-03（DeriveCache）、P-05（PlacedIndex）、P-06（TweenRunner）、P-12（相机矩阵缓存） | 每帧计算量降一个量级；布局抖动消失 | 中（缓存键容易写错，见 §10） |
| **M4 重写路由** | P-09（类型化数组 + 矩形填充 + 剪枝）、P-10（扁平传输）、增量 bundle | 路由 3–5×；松手收敛 < 60ms | 高（视觉走线会变，需要逐场景目视对比） |
| **M5（可选）** | wasm A* | 再 2–3× | 高 |

M1–M3 全部是纯 JS 改动，**不需要碰设计语言**；M4 之后走线形态会变，需对照 `docs/ui-design.md` 的「边线」条款复核（直角倒角 4px、平行走线间距、不穿卡片）。

---

## 9. 验收与回归

1. **指标回归**：把 §1.2 的三个指标写成一个开发期面板（`?perf=1` 打开），每次改动贴 S1/S2/S3 的数字进 PR 描述。
2. **视觉回归**：S1/S2/S3 各截图（静止 / 拖拽中 / 选中 / 冲突 / 集群 / 母卡栈 / 缩放 50% 与 150%），M4 前后对比。
3. **交互回归清单**（这些功能都依赖当前 `state` 语义，改 store 时必测）：
   - 拖动卡片 → 磁吸母卡 → 松手吸附；拖出 → 脱离
   - Ctrl/Shift/长按 → 追加母卡
   - 拖到同种卡片旁边 → 形成集群；拖走 → 解散
   - 网络组标题栏拖动 → 整组移动；拖边框 4 边 4 角缩放；双击标题重命名；双击边框还原
   - 每个浏览器指纹各自的布局与网络组尺寸（换 UA/清 salt 后应是新布局）
   - Safari：卡片、连线、缩放、重命名输入框
4. **Safari 专项**：改完后在 Safari 17/18 复测（历史问题：`foreignObject`、`<pattern>`、CSS `stroke` 过渡，见 `TODO.md` 第 5 项）。

---

## 10. 陷阱（改造时最容易踩的）

1. **`useSyncExternalStore` 的快照必须是稳定引用**：`sel(state)` 每次返回新对象会导致无限重渲染。必须在 `useSlice` 内部缓存上一次结果并用 `eq` 比较。
2. **缓存键不要用对象引用**：`mesh` 每次 poll 都是新对象；`placed` 每次都是新数组。用 `revision` + 短签名。
3. **`state.placed` 现在是 render 期副产物**（`SyncPlacedNodes.ts:129`）。改成 `useMemo` 后，`MagnetLayout.findMagnetTarget`、`MagnetRails` 里读 `state.placed` 的地方会遇到「读到上一帧」的问题。统一改成「显式传参」或「读 `DeriveCache.placed`」。
4. **拖拽直写 DOM 与 React 的和解**：`DragRig` 改过的 `transform` 必须在下一次 React 渲染时与 `state.nodePositions` 一致，否则卡片会"跳回去"。做法：`pointerup` 先 `setNodePosition`，再 `notify()`，且 `DragRig` 在收到同一节点的新 `transform` 前不清理。
5. **相机矩阵缓存失效时机**：`viewBox` 变化、`ResizeObserver` 触发、页面缩放（`devicePixelRatio` 变化）、滚动容器位置变化——四个都要重算，否则点击位置会偏。
6. **反向优化**：不要给 `AgentCard` 加 `useMemo` 缓存 JSX（每帧都变），也不要给 `<g>` 加 `will-change: transform`（SVG 元素上无效且会额外分配层）。
7. **不要在 `pointermove` 里读布局属性**：`clientX/clientY` 是安全的，`getBoundingClientRect` / `getScreenCTM` / `clientWidth` / `offsetWidth` 都会强制同步布局。
8. **`Document.elementsFromPoint`**（`SubnetGroups.ts:129`）在拖拽松手时调用是安全的，但**不要**放进 `pointermove`。

---

## 11. 明确不做的

- 不引入虚拟滚动 / canvas 全量重绘：节点数上限在数百，SVG + 分组隔离足够。
- 不引入状态管理库（Redux/Zustand/Jotai）：现有「可变 state + rAF 合并 + 选择器」已经足够，换库会带来大面积改动且无确定收益。
- 不做 SSR / 首屏骨架优化：这是内网管理面板，`warmEdgeGraph` 的 800ms 已是可接受的首屏等待。
- 不为了性能改设计语言：圆角、双层阴影、动效时长按 `docs/ui-design.md` 执行；性能改造只允许「在移动/拖拽期间降级」，静止态必须保持原样。
