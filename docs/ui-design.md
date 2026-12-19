# Lasitan Cluster 前端设计规范（macOS 设计语言）

> 适用范围：`src/web/src/**`
> 基线：Apple Human Interface Guidelines（macOS Sonoma / Sequoia）
> 强制项标注 **MUST**，建议项标注 SHOULD。任何偏离必须在 PR 说明里写明理由。

---

## 0. 总原则

1. **内容优先于容器**：装饰永远比内容弱。面板、边框、阴影的存在只为划分层级，不为了"看起来丰富"。
2. **克制的动效**：动效只解释空间关系（我从哪来、到哪去），不做入场表演。直接操作（拖拽、缩放）必须 1:1 跟手。
3. **一致的物理感**：同一类控件在任何页面手感相同——同样的圆角、同样的 hover、同样的拖拽阈值。
4. **可预期**：窗口式元素用窗口的方式操作（顶栏拖动、边框缩放、双击缩放）。

---

## 1. 栅格与尺寸

| 项 | 值 |
|---|---|
| 基础栅格 | 4pt（**MUST** 所有间距、尺寸为 4 的倍数） |
| 常用间距 | 4 / 8 / 12 / 16 / 24 / 32 |
| 控件高度 | 28（默认）/ 22（紧凑）/ 32（主操作） |
| 可点击区域 | ≥ 28×28（**MUST**，含图标按钮） |
| 窗口标题栏 | 28–32 高，**MUST** 只有它可拖动 |
| 缩放命中区 | 边 8px、角 14px（**MUST**，视觉上不可见） |
| 最小窗口尺寸 | 240×160 |

---

## 2. 字体

```
font-family: "SF Pro Text", -apple-system, BlinkMacSystemFont, "Segoe UI", system-ui, sans-serif;
```

| 用途 | 字号 / 字重 / 行高 |
|---|---|
| 窗口标题、面板标题 | 13 / 590 / 18 |
| 正文 | 13 / 400 / 18 |
| 次要信息、辅助说明 | 11 / 400 / 15 |
| 数值（统计、速率） | 13 / 510 + `font-variant-numeric: tabular-nums`（**MUST** 数字跳动不抖位） |
| 大标题（罕见） | 22 / 700 / 28，`letter-spacing: -0.01em` |

**MUST** 不用小于 11px 的字；**MUST** 长文本省略用 `text-overflow: ellipsis`，不要硬换行改变高度。

---

## 3. 颜色与材质

- 品牌色保留现有 `--accent: #f38020`，但**只用于强调**（选中、主操作、状态点），不得大面积铺色。
- 语义色沿用 tokens：`--ok / --warn / --danger / --offline`。
- 文本：主 `--text`，次 `--muted`；**MUST** 正文对比度 ≥ 4.5:1。
- 材质（面板、浮层）：
  ```css
  background: rgba(255, 255, 255, 0.72);
  backdrop-filter: blur(20px) saturate(1.6);   /* 仅用于静态浮层 */
  box-shadow: 0 0 0 0.5px rgba(0, 0, 0, 0.06), 0 8px 24px rgba(0, 0, 0, 0.10);
  border-radius: 12px;
  ```
- **MUST NOT** 把 `backdrop-filter` 放在每帧重绘的层上（例如覆盖拓扑 SVG 的常驻浮层），这是当前卡顿源之一。

---

## 4. 圆角与阴影

| 元素 | 圆角 |
|---|---|
| 按钮、输入、标签 | 6 |
| 卡片 | 10 |
| 面板 / 窗口 / 区域框 | 12（大容器 14） |
| 胶囊状态 | 999 |

阴影只用两层（环境 + 投影），**MUST NOT** 用超过 24px 模糊的重阴影，也**MUST NOT** 给正在动画的元素加 `filter: drop-shadow`。

---

## 5. 动效

| 场景 | 时长 | 曲线 |
|---|---|---|
| hover / 按压反馈 | 120ms | `ease-out` |
| 面板开合 | 180–220ms | `cubic-bezier(0.25, 0.1, 0.25, 1)` |
| 相机飞行 / 位置补间 | 320–380ms | `cubic-bezier(0.2, 0, 0, 1)` |
| 直接操作（拖拽、缩放） | 0ms | **MUST** 无缓动，逐帧跟手 |

- **MUST** 尊重 `prefers-reduced-motion: reduce`：关闭装饰性动效（脉冲、浮动、飞行、开合位移），只保留位置瞬时更新。
- **唯一例外**：拓扑上绿色边的 `stroke-dashoffset` 流向（朝母卡的流动虚线）是**数据指示**而不是装饰，`reduce` 下保留但时长翻倍（2.8s→5.6s / 3.6s→7.2s / 2.4s→4.8s），避免快速位移引起不适。
- 只动画 `transform` 与 `opacity`；**MUST NOT** 动画 `filter`、`box-shadow`。`stroke-dashoffset` 只允许用于上述边流动，且**MUST NOT** 用 `transition` 实现。

---

## 6. 窗口式交互（网络组、抽屉等）

这是本次改造的核心，必须与 macOS 窗口一致：

1. **拖动**：只有标题栏可拖，`cursor: move`（不是 `grab`）；拖动整块区域是错误行为。
2. **缩放**：四边 + 四角命中区不可见，光标分别为 `ew-resize / ns-resize / nwse-resize / nesw-resize`；缩放中显示 `is-resizing` 态。
3. **双击标题栏**：切换「适应内容 / 用户尺寸」，与 macOS 的 zoom 行为对齐。
4. **最小尺寸**：到边界后停止响应，不得出现负宽高或翻转。
5. **拖动/缩放中**：不触发点击、不触发重命名、不触发画布平移（`stopPropagation` + `preventDefault`）。
6. **持久化**：位置与尺寸按「浏览器独立标识」隔离保存——首次访问时生成一个随机 `lasitan_browser_id` 存在该浏览器的 localStorage，同一台电脑上的两个浏览器各自一份，互不覆盖；指纹只作为备用信息与记录用途，不再参与键名（`core/BrowserFingerprint.ts`）。布局以浏览器标识为准的原因：指纹会因 Chrome 自动更新改 UA、显卡驱动更新改 WebGL 渲染器、插拔显示器改屏幕尺寸而变化，一旦变化旧布局就再也读不回来。旧版指纹键在首次读取时一次性迁移到新键。
7. **同一角落只放一个面板**：Nginx 面板与主控管理抽屉互斥，打开一个就关掉另一个（`state.nginxOpen` 与 `state.drawerOpen`）。
8. **点空白才关，点卡片只换内容**：抽屉遮罩上的点击不能一律当成关闭。先临时关掉遮罩命中、`elementFromPoint` 找指针下的 `[data-id]`，命中卡片就 `focusTarget(id)` 在面板内换内容，没命中才回首页。判断依据只能是「点到了什么」，不能只看遮罩被点到。

---

## 7. 控件状态

| 状态 | 表现 |
|---|---|
| hover | 背景加深一档（约 4% 黑或 6% 品牌色），不改变尺寸 |
| active | 再加深一档，可加 1px 内阴影 |
| focus | 3px `rgba(243, 128, 32, 0.35)` 外环，**MUST** 键盘可达 |
| disabled | `opacity: 0.5`，`cursor: default`，不响应 hover |
| selected | 品牌色描边 + 3px 淡环，**MUST NOT** 同时用填充反色 |

---

## 8. 渲染与兼容（Safari 专项）

- **MUST** 静态图形用纯 SVG（`rect` / `text` / `tspan`）。`foreignObject` 只允许用于「必须嵌 HTML 控件」的临时场景（例如重命名输入框），且渲染完即卸载。
- **MUST NOT** 依赖 `foreignObject` + `<g transform>` + `viewBox` 缩放这条链路承载常驻内容（Safari 会整块空白）。
- SVG 表现属性（`stroke`、`fill`）**SHOULD** 直接写成元素属性；**MUST NOT** 给它们加 `transition`。
- 全屏背景**MUST NOT** 依赖 `<pattern>` + `vector-effect`（Safari 已知缺陷）。
- 卡片、连线在 Safari 17/18（macOS + iOS）必须实测通过；提交前跑一遍 `prefers-reduced-motion` 与 50%/150% 缩放。

---

## 9. 文案

- 中文优先，按钮动词开头（"保存"、"重新分配"），不用"确定/取消"堆砌。
- 标题用名词短语（"网络组"、"传输配置"），不加句号。
- 空状态必须说明下一步（例："等待 Agent 持 key 入网…" 已符合）。
- **界面上只写名称**：功能名称（"网站列表"、"监听端口"、"证书"）与实体名称（卡片名、站点名、证书名、地址、端口）。任何"为什么/怎么做"的解释句**MUST NOT** 直接印在页面上，一律放进 `ui/Hint.tsx` 的 `?` 提示符号（悬停展开、点击/点按固定、键盘聚焦同样展开，气泡用 portal + `position: fixed`，不会被滚动容器裁掉）。
- 例外：真实状态与错误（"离线"、"未运行"、"证书 2027-01-01 到期"、接口报错）属于数据，可以直接显示。

---

## 10. 触屏（与鼠标同权）

所有操作都必须能用一根手指完成，桌面尺寸与观感不变，只放大不可见的命中区：

| 场景 | 规则 |
|---|---|
| 命中区 | `@media (pointer: coarse)` 下按钮/开关/图标 ≥ 40–44pt；`.icon-btn` 40×40；抽屉缩放边 8px → 18px、角 → 26px；网络组标题栏 28px 视觉 + 48px 透明拖动带（`.subnet-zone-bar-hit`）；缩放把手 8/14 → 22/30 |
| 只有 hover 才出现的东西 | **MUST** 在 `@media (hover: none)` 下默认可见（如 `.edit-hint`） |
| `title` 提示 | 触屏没有 hover：解释改 `Hint`；纯图标按钮至少要有 `aria-label` |
| 双击 | 触屏不稳定：网络组标题栏**长按 450ms** 改名（`LONG_PRESS_MS`），双击仍对鼠标有效 |
| 手势 | 画布 `touch-action: none`（自管平移/双指缩放）；面板滚动区 `touch-action: pan-y` + `overscroll-behavior: contain` + `-webkit-overflow-scrolling: touch` |
| 输入框 | `pointer: coarse` 下字号 16px（否则 iOS 聚焦会放大整页） |
| 手势中断 | `pointercancel` / 窗口失焦 / 切标签页 / 右键菜单都必须清理拖拽态（`app/MotionWatchdog.ts`），否则 `.stage.is-moving` 常驻，边流动与路由一起僵死 |

---

## 11. 检查清单（提交前自查）

- [ ] 间距、尺寸都是 4 的倍数
- [ ] 可点击区域 ≥ 28px（鼠标）/ 40–44px（触屏），键盘可达，focus 环可见
- [ ] 页面上没有解释句：解释都在 `Hint` 的 `?` 里，`title` 不是唯一来源
- [ ] 只有 hover 才出现的内容在 `@media (hover: none)` 下也可见
- [ ] 拖拽只在标题栏命中，边框缩放光标正确，长按/`pointercancel` 都能收尾
- [ ] 无 `filter` / `box-shadow` 动画；`backdrop-filter` 不在实时层上
- [ ] 没有新增常驻 `foreignObject`
- [ ] Safari + reduced-motion（含 `reduce`）下显示与交互正常，绿色边仍在流动
- [ ] 位置/尺寸读写在 `ScopedStorage` 命名空间内
