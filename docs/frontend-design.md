# DockFerry · 前端设计文档

> 版本 v0.2 · 2026-11-24 · 单用户、开源项目（DockFerry：把 Docker 容器“摆渡”到代理上）
> 内核：sing-box ｜ 前端：Next.js ｜ 部署：NAS（192.168.50.31）Docker

---

## 1. 概述

### 1.1 目标
在 NAS 上跑一个 **sing-box 透明代理网关**，用 Web 面板管理：

1. **容器分流**：指定哪些 Docker 容器的流量走代理（容器加入专用网络 `dockferry-net` 就走代理，移出就恢复直连）。
2. **内置 DNS**：分流解析（国内 / 国外上游）、FakeIP、本地记录、广告过滤、查询日志。
3. **完整代理管理**：节点、订阅、策略组、路由规则、规则集、实时连接、流量统计、日志、配置备份与回滚。

只有自己一个人用，所以：单用户、不做多租户和权限分级，但登录鉴权必须有（面板能改路由和 Docker）。

### 1.2 部署拓扑

```
 浏览器 (局域网 / Tailscale)
    │  HTTPS / WS
    ▼
┌────────────────────────── NAS Docker ──────────────────────────┐
│  dockferry-web (Next.js, standalone)                              │
│     │  只负责 UI，/api/* 和 /ws/* 反向代理给后端（BFF）          │
│     ▼                                                           │
│  dockferry-core (后端 API，建议 Go)                                │
│     ├── 生成 sing-box config.json，热重载 / 重启                 │
│     ├── sing-box Clash API (127.0.0.1:9090) ← 流量/连接/日志/延迟 │
│     ├── Docker socket (/var/run/docker.sock) ← 容器、网络        │
│     ├── nftables：对 dockferry-net 子网做 TPROXY + DNS(53) 劫持      │
│     └── SQLite：配置、流量历史、DNS 日志                          │
│                                                                 │
│  dockferry-net (bridge, 例 172.30.0.0/24)                            │
│     ├── jellyfin   ──┐                                          │
│     ├── qbittorrent ─┼─ 出站流量 → TPROXY → sing-box → 节点/直连 │
│     └── ...        ──┘                                          │
└─────────────────────────────────────────────────────────────────┘
```

**容器分流原理（前端需要理解，用于提示文案）**
- 后端创建 bridge 网络 `dockferry-net`，并在宿主机上用 nftables 把这个子网的出站流量 TPROXY 到 sing-box，同时把 53 端口劫持到内置 DNS。
- “走代理”开关 = `docker network connect --gw-priority 100 dockferry-net <容器>`（Docker 28+ 支持 `gw-priority`，NAS 上是 29.x）。这样默认路由走 dockferry-net，原来的网络和端口映射保留。关闭开关 = `disconnect`。
- 不需要重建容器；但**已经建立的长连接不会自动切换**，前端要提示用户“可能需要重启容器”，并提供“重启容器”按钮。
- ⚠️ 后端的策略路由表和 rule 优先级要避开 Tailscale 用的 5210–5270 / 表 52。

---

## 2. 技术栈

| 类别 | 选型 | 说明 |
|---|---|---|
| 框架 | **Next.js 16（App Router）** + React 19 + TypeScript (strict) | 页面用 RSC 做外壳，数据交互放在 Client Component |
| 样式 | Tailwind CSS v4 + **shadcn/ui**（Radix）| 组件源码放进项目里，可以随便改 |
| 图标 | lucide-react | |
| 服务端状态 | **TanStack Query v5** | 缓存、轮询、乐观更新 |
| 界面状态 | Zustand | 侧边栏、待应用改动、日志暂停等 |
| 表单 | React Hook Form + **Zod** | 同一份 Zod schema 同时用于表单校验和 API 类型 |
| 表格 | TanStack Table + TanStack Virtual | 连接表、DNS 日志会有上万行，需要虚拟滚动 |
| 图表 | Recharts | 实时速率、历史流量 |
| 代码编辑 | Monaco Editor（`@monaco-editor/react`）| 查看/编辑 config.json，diff 视图 |
| 拖拽 | dnd-kit | 规则、策略组排序 |
| 实时 | 原生 WebSocket（封装成 hook，带自动重连） | 流量 / 连接 / 日志 / DNS 日志 |
| 主题 | next-themes | 默认暗色，可切换亮色 / 跟随系统 |
| 其它 | sonner（toast）、cmdk（⌘K 命令面板）、date-fns、qrcode（导出分享二维码） | |
| 工程化 | pnpm、ESLint + Prettier、Vitest + Testing Library、Playwright（E2E）、MSW（mock 后端） | MSW 让前端在没有后端时也能开发 |
| 构建 | `output: 'standalone'`，多阶段 Dockerfile，`docker --context nas compose up -d --build` | |

---

## 3. 信息架构

### 3.1 侧边栏

```
◉ 仪表盘
代理
  ├ 节点
  ├ 订阅
  ├ 策略组
  ├ 路由规则
  └ 规则集
容器
  ├ 容器列表
  └ 代理网络
DNS
  ├ 上游服务器
  ├ 分流规则
  ├ 本地记录
  ├ 广告过滤
  ├ 查询日志
  └ 缓存
监控
  ├ 实时连接
  ├ 流量统计
  └ 日志
系统
  ├ 常规设置
  ├ 配置文件
  ├ 备份与恢复
  ├ 内核管理
  └ 安全
```

### 3.2 路由表与页面功能

#### `/` 仪表盘
- 顶部状态卡：sing-box 运行状态 / 版本 / 运行时长、当前出口 IP + 国家地区（直连和代理各测一次）、走代理的容器数 / 总容器数。
- 实时上下行速率折线图（最近 60 秒，WS `/ws/traffic`）。
- 今日流量 / 本月流量（直连 vs 代理）。
- 活跃连接数、DNS 今日查询数、拦截率、缓存命中率。
- Top 5：流量最多的容器、访问最多的域名、使用最多的节点。
- 快捷操作：切换代理模式（规则 / 全局 / 直连）、重载配置、批量测速。

#### 代理

| 路由 | 功能 |
|---|---|
| `/proxies/nodes` | 节点卡片/表格两种视图；按订阅、协议、地区筛选；单个/批量延迟测试；手动添加（vmess / vless(+reality) / trojan / shadowsocks / hysteria2 / tuic / anytls / wireguard / socks / http，每种协议一个动态表单）；粘贴分享链接或 base64 批量导入；导出分享链接/二维码；启用/禁用 |
| `/proxies/subscriptions` | 订阅增删改；自动更新间隔；手动更新；显示已用/剩余流量、到期时间（解析 `subscription-userinfo`）；节点过滤（包含/排除正则）、重命名规则；更新历史与失败原因 |
| `/proxies/groups` | 策略组：selector（手选）/ urltest（自动选最快）/ fallback（故障转移）/ loadbalance；成员可以是节点、其它组、按正则自动匹配；拖拽排序；selector 组可以直接点选当前节点 |
| `/proxies/rules` | 路由规则列表，拖拽排序（越靠上优先级越高）；匹配类型：domain / domain_suffix / domain_keyword / domain_regex / geosite / geoip / ip_cidr / source_ip_cidr（按容器）/ port / rule_set / 逻辑组合（and/or）；出站：任意策略组 / direct / block；“规则测试器”：输入域名或 IP，显示会命中哪条规则 |
| `/proxies/rulesets` | 远程 rule-set（`.srs` / json）的地址、更新间隔、最近更新时间、条目数；内置常用规则集一键添加 |

#### 容器

| 路由 | 功能 |
|---|---|
| `/containers` | 列出 NAS 上所有容器：名称、镜像、状态、所在网络、IP、实时速率；**“走代理”开关**（`ContainerProxyToggle`）；可以给每个容器指定出站（默认走“规则模式”，也可以固定某个策略组或全部直连）；批量操作；按 compose 项目分组；搜索/筛选（只看走代理的） |
| 容器详情抽屉 | 基本信息、网络、该容器的实时连接、最近 DNS 查询、24 小时流量曲线、操作（重启 / 移出代理网络） |
| `/containers/network` | dockferry-net 状态（存在 / 缺失 / 配置漂移）；子网、网关 IP、driver（bridge / macvlan）；nftables 规则状态检查；“一键创建 / 修复”；自动加入规则：按容器 label（如 `dockferry.proxy=true`）或名称正则，新容器启动时自动加入 |

#### DNS

| 路由 | 功能 |
|---|---|
| `/dns/servers` | 上游服务器（UDP / TCP / DoH / DoT / DoQ / DHCP），分组：国内、国外、Bootstrap；延迟测速；启用/禁用 |
| `/dns/rules` | DNS 分流规则（域名/geosite/rule_set → 哪个上游）；FakeIP 开关、网段、排除列表；国外域名防污染策略；ECS 设置 |
| `/dns/records` | 本地记录 A / AAAA / CNAME / TXT（如 `nas.lan → 192.168.50.31`）；hosts 批量导入；泛域名 `*.home.lan` |
| `/dns/filters` | 广告过滤列表订阅（AdGuard / hosts 格式），条目数、更新时间；自定义黑名单 / 白名单；拦截方式（NXDOMAIN / 0.0.0.0） |
| `/dns/logs` | 实时查询日志（WS `/ws/dns`）：时间、客户端（自动映射成容器名）、域名、类型、上游、耗时、结果、状态（正常 / 缓存 / 拦截 / FakeIP）；暂停 / 清屏 / 筛选；行内操作：“拦截此域名”“加入白名单”“添加路由规则” |
| `/dns/cache` | 缓存条目数、命中率；按域名查询缓存；清空缓存 |

#### 监控

| 路由 | 功能 |
|---|---|
| `/monitor/connections` | 实时连接表（WS `/ws/connections`）：来源（容器名）、目标域名/IP:端口、协议、命中规则、出站链路、上传/下载、时长；筛选、排序；断开单个 / 断开全部 / 按筛选结果断开 |
| `/monitor/traffic` | 历史流量：按小时/天/月；维度：容器、节点、出站；堆叠面积图 + 排行表 |
| `/monitor/logs` | sing-box + 后端日志（WS `/ws/logs`）；级别过滤（debug/info/warn/error）、关键词高亮、暂停、下载 |

#### 系统

| 路由 | 功能 |
|---|---|
| `/settings/general` | 代理模式默认值、入站（mixed 端口、tproxy 端口）、日志级别、嗅探（sniff）、IPv6 开关、延迟测试地址与超时、订阅更新使用的出站 |
| `/settings/config` | Monaco 只读查看当前生成的 config.json；“高级模式”下允许手写覆盖片段（JSON merge）；应用前 diff；`sing-box check` 校验结果 |
| `/settings/backup` | 导出 / 导入完整配置（JSON）；自动快照列表（每次应用前生成），任意快照可以 diff 和回滚 |
| `/settings/core` | sing-box 版本、检查更新、升级、重启；geoip / geosite 数据库更新 |
| `/settings/security` | 修改密码、当前会话列表（可踢出）、API Token（给脚本用）、访问来源限制（只允许局域网 / Tailscale 网段） |
| `/login` | 密码登录 |
| `/setup` | 首次运行向导（见 3.3）；后端未初始化时所有页面都跳转到这里 |


### 3.3 首次运行向导 `/setup`

后端未初始化（`GET /setup/status` 返回 `initialized: false`）时，`proxy.ts` 把所有页面重定向到 `/setup`，此时不需要登录；初始化完成后再访问 `/setup` 会跳回仪表盘。已登录用户可以从 **系统 → 内核管理 / 安全** 里的“重新运行初始化向导”进入 `/setup?rerun=1`（密码步骤可跳过，表示保持当前密码）。

分步向导，每步一个大图标 + 一句说明，顶部显示进度（第 n / 8 步 + 步骤圆点）：

| 步骤 | 内容 | 说明 |
|---|---|---|
| 1 欢迎 | 简介 + “开始” | |
| 2 管理员密码 | 密码 + 确认（≥ 8 位） | 取代“后端随机生成初始密码” |
| 3 环境检查 | Docker socket、nftables、TPROXY 内核模块、sing-box 版本、端口占用、Tailscale 共存 | 每项 通过 / 警告 / 失败；失败项给出修复命令；有失败项时不能下一步，可“重新检查” |
| 4 创建代理网络 | 网络名（默认 `dockferry-net`）、子网（`172.30.0.0/24`）、网关（`172.30.0.1`） | “一键创建”立即执行（`POST /setup/network`） |
| 5 订阅 / 节点 | 订阅地址，或粘贴分享链接 | 可跳过 |
| 6 DNS 预设 | 国内优先 / 国外优先；广告过滤 开/关；FakeIP 开/关 | |
| 7 选择容器 | 勾选要走代理的运行中容器 | 可跳过 |
| 8 确认 | 汇总 → “应用”（`POST /setup/complete`）→ 完成页 → 进入仪表盘 | 完成后后端签发会话 Cookie，直接登录；同时生成快照“初始化向导” |

---

## 4. 布局与交互规范

### 4.1 整体布局

```
┌──────────┬──────────────────────────────────────────────────┐
│  LOGO    │ 面包屑          ● 运行中  出口 🇯🇵 1.2.3.4  ⌘K  ☾  │ ← 顶栏
│          ├──────────────────────────────────────────────────┤
│  侧边栏   │                                                  │
│ (可折叠成 │   页面标题                        [主操作按钮]    │
│  图标栏)  │   ─────────────────────────────────────────────   │
│          │   内容区（max-w 1440，卡片 / 表格）               │
│          │                                                  │
│          ├──────────────────────────────────────────────────┤
│          │ ⚠ 3 项改动待应用    [查看差异] [放弃] [应用]       │ ← PendingChangesBar
└──────────┴──────────────────────────────────────────────────┘
```

### 4.2 核心交互约定

1. **改动 → 待应用（草稿模式）**
   修改节点、规则、DNS 等**影响 sing-box 配置**的东西时，先存为草稿。底部出现 `PendingChangesBar` 显示改动数量，点“查看差异”弹出 `JsonDiffDialog`，点“应用”后后端生成配置、`sing-box check` 校验、自动快照、热重载。校验失败时显示错误并定位到相关资源。
   *例外*：selector 切换节点、断开连接、容器加入/移出网络——这些立即生效，不走草稿。
2. **危险操作二次确认**：删除订阅、断开全部连接、恢复快照、重启内核。用 AlertDialog，关键操作要求输入名称确认。
3. **乐观更新**：开关类操作（启用节点、容器走代理）立即翻转 UI，失败时回滚并 toast 报错。
4. **实时数据**：WS 断开时顶栏状态灯变黄，显示“重连中”，指数退避重连；页面切到后台时暂停订阅，节省资源。
5. **命令面板 ⌘K**：跳转页面、搜索节点/容器/域名、快速操作（测速全部、切换模式、重载配置）。
6. **快捷键**：`g d` 仪表盘、`g c` 容器、`g l` 日志、`/` 聚焦搜索、`space` 暂停日志流。
7. **空状态**：每个列表都有引导，例如节点为空时显示“添加订阅 / 粘贴链接”两个按钮。
8. **手机适配**：< 768px 时侧边栏变成抽屉，表格变成卡片列表，PendingChangesBar 固定在底部。至少保证手机能看状态、切节点、开关容器代理。

---

## 5. 视觉设计

### 5.1 风格
干净、透气的运维面板（参考 Vercel / shadcn neutral）。**只用白、灰、黑**：没有品牌主色，primary 在亮色下是近黑、暗色下是近白。默认暗色。
状态色（成功 / 警告 / 错误）低饱和，只出现在很小的地方：状态圆点、LatencyPill 的小圆点、图标。徽章、按钮、背景都不用彩色（危险按钮 = 中性描边 + 红色文字）。

信息密度：每页只突出最重要的信息，次要字段放进详情抽屉、悬浮提示或“列”菜单（表格默认少显示几列）；页面标题下的描述最多一行；表单用小标题分组；仪表盘先 4 个大数字，再 1 个大图表，其余往下排。

### 5.2 颜色 Token（CSS 变量，shadcn 约定，OKLCH）

| Token | 暗色 | 亮色 | 用途 |
|---|---|---|---|
| `--background` | `oklch(0.145 0 0)` | `oklch(1 0 0)` | 页面背景 |
| `--card` | `oklch(0.175 0 0)` | `oklch(1 0 0)` | 卡片 |
| `--border` | `oklch(0.26 0 0)` | `oklch(0.922 0 0)` | 边框 |
| `--foreground` | `oklch(0.97 0 0)` | `oklch(0.145 0 0)` | 正文 |
| `--muted-foreground` | `oklch(0.68 0 0)` | `oklch(0.52 0 0)` | 次要文字 |
| `--primary` | `oklch(0.93 0 0)` 近白 | `oklch(0.205 0 0)` 近黑 | 主按钮、选中态 |
| `--success` | `oklch(0.72 0.08 150)` | `oklch(0.58 0.09 150)` | 仅圆点 / 图标：运行中、低延迟 |
| `--warning` | `oklch(0.80 0.09 80)` | `oklch(0.66 0.10 75)` | 仅圆点 / 图标：中等延迟、警告 |
| `--caution` | `oklch(0.74 0.09 55)` | `oklch(0.62 0.10 50)` | 仅圆点：高延迟（> 400ms） |
| `--destructive` | `oklch(0.68 0.10 25)` | `oklch(0.55 0.12 25)` | 仅圆点 / 图标 / 小字：错误、超时、拦截 |
| `--chart-down` | `oklch(0.93 0 0)` 实线 | `oklch(0.205 0 0)` 实线 | 下载曲线 |
| `--chart-up` | `oklch(0.58 0 0)` 虚线 | `oklch(0.60 0 0)` 虚线 | 上传曲线（用明度 + 线型区分，不用彩色） |
| `--chart-1…5` | `0.93 / 0.76 / 0.60 / 0.46 / 0.34` | `0.205 / 0.40 / 0.55 / 0.70 / 0.83` | 堆叠图等多系列：不同深浅的灰（`oklch(L 0 0)`） |

### 5.3 状态语义
- **延迟**（`LatencyPill`）：只给小圆点上色，< 150ms 绿 · 150–400ms 黄 · > 400ms 橙 · 超时 红 · 未测 灰；数字本身是正文色。
- **出站标签**：代理 = 实心（前景色底），直连 = 灰底，拦截 = 描边 + 删除线。
- **国旗**：Windows 不渲染国旗 emoji，统一用 `CountryFlag` 组件（`country-flag-icons` 的本地 SVG，圆角小国旗）。
- **容器状态**：running 绿点、exited 灰点、restarting 黄点闪烁。

### 5.4 字体与尺寸
- 界面：Inter + 系统中文字体（`PingFang SC`, `Microsoft YaHei`）。
- 等宽：JetBrains Mono —— IP、域名、端口、日志、JSON 全部用等宽，并开启 `tabular-nums` 防止数字跳动。
- 基础字号 **15px**（根字号 107.14%，`text-sm` = 15px，间距同比放大）；表格行高约 52px、单元格左右 16px；卡片内边距 24px，卡片间距 20px，页面区块之间留更多空白；圆角 `--radius: 0.625rem`。
- 加载用骨架屏，不用全屏 spinner；错误状态显示原因 + 重试按钮。

---

## 6. 目录结构

```
web/
├── app/
│   ├── (auth)/login/page.tsx
│   ├── (auth)/setup/page.tsx       # 首次运行向导
│   ├── (dashboard)/
│   │   ├── layout.tsx              # 侧边栏 + 顶栏 + PendingChangesBar
│   │   ├── page.tsx                # 仪表盘
│   │   ├── proxies/{nodes,subscriptions,groups,rules,rulesets}/page.tsx
│   │   ├── containers/page.tsx
│   │   ├── containers/network/page.tsx
│   │   ├── dns/{servers,rules,records,filters,logs,cache}/page.tsx
│   │   ├── monitor/{connections,traffic,logs}/page.tsx
│   │   └── settings/{general,config,backup,core,security}/page.tsx
│   ├── layout.tsx                  # ThemeProvider、QueryProvider、Toaster
│   └── globals.css                 # Tailwind v4 + 颜色 token
├── components/
│   ├── ui/                         # shadcn 生成的基础组件
│   ├── layout/                     # Sidebar、Topbar、CommandMenu、PendingChangesBar
│   ├── common/                     # StatusBadge、LatencyPill、Mono、EmptyState、ConfirmDialog
│   ├── proxies/ containers/ dns/ monitor/ settings/   # 按功能分组的业务组件
├── lib/
│   ├── api/                        # 类型化 fetch 客户端，每个资源一个文件
│   ├── ws/                         # useWebSocket、各个频道的 hook
│   ├── query-keys.ts
│   └── utils.ts                    # 格式化字节/速率/时长
├── schemas/                        # Zod：node.ts、rule.ts、dns.ts、container.ts ...
├── stores/                         # Zustand：ui-store、pending-store、log-store
├── hooks/
├── mocks/                          # MSW handlers + 假数据
├── proxy.ts                        # Next 16 的 proxy（原 middleware）：未登录跳转 /login
├── next.config.ts                  # output: 'standalone'，rewrites /api /ws → dockferry-core
└── Dockerfile
```

---

## 7. 数据层与 API 约定

### 7.1 原则
- Next.js **只做 UI + 反向代理**，不直接访问 Docker socket，也不碰 sing-box 配置，所有逻辑在 dockferry-core。
- 浏览器只访问同源的 `/api/v1/*` 和 `/ws/*`，由 Next rewrites 转发给后端，这样不用处理跨域，Cookie 也能直接带上。
- 所有响应用 Zod 解析，类型由 schema 推导（`z.infer`），后端改字段时前端能立刻发现。

### 7.2 REST 资源（`/api/v1`）

| 资源 | 接口 |
|---|---|
| 初始化 | `GET /setup/status`（`{initialized, hasPassword, version}`，无需登录）、`POST /setup/check`（环境检查列表 `{id, name, status: pass/warn/fail, detail, fix}`）、`POST /setup/network`（`{name, subnet, gateway}`，立即创建）、`POST /setup/complete`（`{password, network, subscription, nodeLinks, dns: {preset, adblock, fakeip}, containers}`，完成后签发会话 Cookie）。已初始化后，除 `status` 外的 `/setup/*` 需要登录 |
| 认证 | `POST /auth/login`、`POST /auth/logout`、`GET /auth/me`、`GET/DELETE /auth/sessions` |
| 概览 | `GET /overview`、`GET /egress-ip` |
| 节点 | `GET/POST /nodes`、`PATCH/DELETE /nodes/:id`、`POST /nodes/import`、`POST /nodes/delay`（批量测速） |
| 订阅 | `GET/POST /subscriptions`、`PATCH/DELETE /subscriptions/:id`、`POST /subscriptions/:id/refresh` |
| 策略组 | `GET/POST /groups`、`PATCH/DELETE /groups/:id`、`PUT /groups/:id/selected`（立即生效）、`PUT /groups/order` |
| 规则 | `GET/POST /rules`、`PATCH/DELETE /rules/:id`、`PUT /rules/order`、`POST /rules/test` |
| 规则集 | `GET/POST /rulesets`、`PATCH/DELETE /rulesets/:id`、`POST /rulesets/:id/refresh` |
| 容器 | `GET /containers`、`GET /containers/:id`、`PUT /containers/:id/proxy`（`{enabled, outbound}`）、`POST /containers/:id/restart` |
| 代理网络 | `GET /network`、`PUT /network`、`POST /network/repair`、`GET/PUT /network/auto-join` |
| DNS | `/dns/servers`、`/dns/rules`、`/dns/records`、`/dns/filters`（均为 CRUD）、`POST /dns/servers/:id/test`、`GET /dns/cache`、`DELETE /dns/cache`、`GET /dns/stats` |
| 连接 | `DELETE /connections/:id`、`DELETE /connections`（可带筛选条件） |
| 流量 | `GET /traffic/history?range=24h&groupBy=container` |
| 配置 | `GET /config/pending`（草稿 diff）、`POST /config/apply`、`DELETE /config/pending`、`GET /config/current`、`PUT /config/override` |
| 快照 | `GET /snapshots`、`GET /snapshots/:id/diff`、`POST /snapshots/:id/restore`、`GET /export`、`POST /import` |
| 内核 | `GET /core`、`POST /core/restart`、`POST /core/upgrade`、`POST /core/geo-update` |
| 设置 | `GET/PUT /settings` |

**统一错误格式**：`{ "error": { "code": "CONFIG_CHECK_FAILED", "message": "...", "details": {...} } }`，前端按 `code` 显示中文提示。

### 7.3 WebSocket 频道

| 路径 | 内容 | 频率 |
|---|---|---|
| `/ws/traffic` | `{up, down}` 字节/秒，可加 `?container=` | 1s |
| `/ws/connections` | 全量快照 + 增量（新增/关闭/流量变化） | 1s |
| `/ws/logs?level=info` | 日志行 | 实时 |
| `/ws/dns` | DNS 查询记录 | 实时 |
| `/ws/events` | 系统事件：配置已应用、订阅更新完成、容器启动/停止、内核崩溃 | 实时 |

`/ws/events` 收到事件后调用 `queryClient.invalidateQueries` 刷新对应数据，并弹 toast。

### 7.4 Query Key 约定
```ts
qk.nodes.list(filters)  → ['nodes', 'list', filters]
qk.nodes.detail(id)     → ['nodes', 'detail', id]
qk.containers.list()    → ['containers', 'list']
qk.config.pending()     → ['config', 'pending']
```
任何会产生草稿的 mutation 成功后，都要 invalidate `['config', 'pending']`。

### 7.5 前端性能
- 连接表、DNS 日志、系统日志：环形缓冲区（默认保留 5000 行），配合虚拟滚动；WS 消息先攒批，每帧（requestAnimationFrame）只 setState 一次。
- 仪表盘的图表只保留最近 60 个点。

---

## 8. 认证与安全

- 单用户：管理员密码在首次运行向导（`/setup`）里设置；未初始化时后端只开放 `/setup/*`。
- 登录后发放 `httpOnly; Secure; SameSite=Strict` 的会话 Cookie（名称 `dockferry_session`）；`proxy.ts` 检查 Cookie，没有就跳转 `/login`（真正的鉴权在后端做，前端只负责跳转）。
- 写操作带 CSRF 防护（SameSite + 校验 Origin 头）。
- 登录失败限流；可以只允许 `192.168.50.0/24` 和 Tailscale 网段访问。
- 面板不暴露到公网；需要远程访问就走 Tailscale。

---

## 9. 关键组件清单

| 组件 | 说明 |
|---|---|
| `AppSidebar` / `Topbar` | 布局；顶栏显示内核状态灯、出口 IP、⌘K、主题切换 |
| `CommandMenu` | cmdk 命令面板 |
| `PendingChangesBar` | 草稿改动数量 + 查看差异 / 放弃 / 应用 |
| `JsonDiffDialog` | Monaco diff 视图，显示 sing-box 配置改动 |
| `StatusBadge` | 运行状态（圆点 + 文字） |
| `CountryFlag` | 地区代码 → 圆角 SVG 小国旗（节点、出口 IP、Top 节点、策略组等） |
| `SetupWizard` | 首次运行向导（`/setup`） |
| `LatencyPill` | 延迟数值 + 颜色分级，点击重新测速 |
| `TrafficSparkline` / `TrafficChart` | 迷你速率图 / 完整流量图 |
| `NodeCard` / `NodeForm` | 节点卡片；按协议切换字段的动态表单（Zod discriminated union） |
| `GroupEditor` | 策略组成员选择 + 拖拽排序 |
| `RuleEditor` / `RuleTester` | 可拖拽的规则列表 + 命中测试 |
| `ContainerTable` / `ContainerProxyToggle` / `ContainerDrawer` | 容器列表、走代理开关、详情抽屉 |
| `OutboundSelect` | 统一的出站选择器（策略组 / direct / block） |
| `LiveTable` | 通用实时表格（虚拟滚动 + 暂停 + 筛选），用于连接和 DNS 日志 |
| `LogViewer` | 等宽日志查看器，级别着色、关键词高亮 |
| `ByteText` / `SpeedText` / `DurationText` | 统一的格式化显示（`1.2 MB/s`） |
| `ConfirmDialog` / `EmptyState` / `ErrorState` | 通用状态组件 |

---

## 10. 开发里程碑

| 阶段 | 内容 | 完成标准 |
|---|---|---|
| **M1 骨架** | 项目初始化、shadcn、主题、布局、登录、首次运行向导、mock、仪表盘（假数据） | 首次打开进入向导，完成后能看到仪表盘，暗/亮主题切换正常 |
| **M2 代理** | 节点、订阅、策略组、规则、规则集、草稿 + diff + 应用 | 能导入订阅、切换节点、改规则并应用 |
| **M3 容器** | 容器列表、走代理开关、代理网络页、自动加入规则、容器详情 | 打开开关后容器出口 IP 变成代理 IP |
| **M4 DNS** | 上游、分流规则、FakeIP、本地记录、广告过滤、查询日志、缓存 | 容器里 `nslookup` 结果符合规则，日志页能看到查询 |
| **M5 监控** | 实时连接、历史流量、日志 | 几千条连接时页面流畅（60fps） |
| **M6 打磨** | 备份/快照/回滚、内核升级、安全设置、⌘K、快捷键、手机适配、E2E 测试 | Playwright 覆盖主流程 |

---

## 11. 开放问题

1. **后端语言**：建议用 Go —— 可以把 sing-box 当库嵌入，或者作为子进程管理；Docker SDK 和 nftables 库都成熟。需要单独写一份后端设计文档。
2. **数据存储**：SQLite（配置、快照、按小时聚合的流量、最近 N 天的 DNS 日志），需要定保留策略。
3. **dockferry-core 运行方式**：要用 `network_mode: host` + `NET_ADMIN` 权限才能操作 nftables 和 TPROXY，部署时需要确认。
4. **IPv6**：dockferry-net 要不要开 IPv6？不开的话要确保容器不会绕过代理走 v6 直连。
5. **局域网其他设备**（手机、电脑）以后是否也想把网关当 DNS / 旁路由用？如果要，DNS 需要监听宿主机 53 端口，前端要加“客户端”页面。
