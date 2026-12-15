# DockFerry 后端设计与协作分工

**目标：** 让现有 Next.js 界面按阶段接入真实 Go 后端，在不改变原有前端 Mock 开发方式的前提下，逐步启用配置管理、Docker 容器分流、DNS 与监控。本文是实现设计，不代表功能已通过验收。完成状态只记录在 [接入计划](backend-integration-plan.md)；审查模型使用 [审查指南](backend-review-guide.md)。

## 1. 从哪开始

- `web/` 是已存在的 Next.js 前端。`web/lib/api/` 和 `web/schemas/` 是当前客户端实际使用的请求、响应合同；[前端设计 §7](frontend-design.md#7-数据层与-api-约定) 是功能范围参考。遇到差异先核对代码，再更新文档与测试，不按旧表直接造接口。
- 仓库根目录已有服务入口、HTTP 路由、初始化、管理员密码及会话、面板概览和 WebSocket 日志代码。现阶段只交付**面板能力**，没有真实的 Docker、sing-box、DNS 或流量功能。
- 前端 `typecheck` 和 `lint` 已运行通过；ESLint 有 9 条警告。Go 工具链运行未获权限，Go 编译、Go 测试、浏览器真实链路均**未验证**。先完成 M1 基线验收，再扩展服务入口。

## 2. 三个协作模型怎么配合

| 模型 | 负责 | 主要写入范围 | 第一批交付 |
|---|---|---|---|
| **A：Go 控制面** | M1 Go 基线；后续负责接口、存储、配置版本和代理/DNS 配置模型 | 根目录 Go 代码的 HTTP、认证、存储、配置、业务服务与相应测试；共享路由和 `go.mod` 由 A 汇总 | Go 编译与测试；覆盖初始化、重启、鉴权、会话撤销、日志握手；报告实际结果 |
| **B：前端联调与测试** | Next.js 同源代理、合同校验、Mock 回归与浏览器验收；后续分阶段启用界面 | `web/` 与前端测试；不修改 Go 业务实现 | 真实 Go 模式 E2E（初始化→进入仪表盘→日志→退出→重新登录），再独立跑 Mock 流程 |
| **C：独立审查** | 验证设计、实现和测试证据，不同时改实现 | 默认只读；依据 [审查指南](backend-review-guide.md) 输出分级发现与放行结论 | 先审 M1；列出可复现的缺陷、未运行的验收项及阻断理由 |

主协调者接收三个模型的结果，处理冲突、整理协议变更，并在通过验收后更新计划表。M1 放行后可把 sing-box/Docker/nftables 适配的实现从控制面拆成独立任务：先商定接口，适配作者只改各自适配目录，注册、依赖和权限配置仍由主协调者汇总。不要让多个模型同时改同一入口、同一 Zod schema 或同一计划表。各模型交付时附：改了什么、实际执行的命令和结果、未验收项、需要谁接续。不要求推送、发布或部署。

## 3. 服务边界

**部署形态：全部组件都是 Docker 容器，没有裸机进程。** 目标环境是 NAS 上的 Docker（29.x）：

```text
NAS Docker
├─ dockferry-web    Next.js（页面、同源转发）
├─ dockferry-core   Go（鉴权、管理 API、状态流）
│    ├─ 存储：配置/草稿/快照/应用记录（SQLite 或外部 PostgreSQL）
│    ├─ 写 sing-box 配置到共享卷，校验后 docker restart singbox
│    ├─ Clash API → singbox 容器（流量/连接/日志/延迟）
│    ├─ Docker socket (/var/run/docker.sock) ← 容器、网络管理
│    └─ NET_ADMIN + 受控网络 ← 直接在宿主机写 nftables / 策略路由
├─ singbox          独立容器，只跑内核；配置只读挂载，不暴露控制端口给浏览器
└─ dockferry-net    bridge 网络，被分流的容器加入这里
```

关键决策（影响 platform/* 适配层的形态）：

> **实际落地（2026-12-09）：** 第一版部署没有采用下面的“独立 singbox 容器”，而是 core 容器（host 网络 + NET_ADMIN）内把 sing-box 当子进程运行（`platform/singbox.Local`），配置写在数据卷、`sing-box check` 校验、重启子进程生效、失败回滚到上一版本；core 启动时用活跃配置自动拉起内核。这样 TPROXY 入站和 nftables 在同一个网络命名空间，少一层容器间编排。代价：升级内核要换 core 镜像，内核崩溃时由 core 报告状态（不会拖垮面板进程）。部署文件见 `deploy/`，验收记录见 backend-integration-plan.md 的 M3 一节。

- **sing-box 是独立容器，不是 core 的子进程。** core 通过共享配置卷写候选配置、用 `sing-box check`（在 singbox 容器内执行）校验、`docker restart` 生效；内核崩溃/升级不拖累面板，升级内核 = 换 singbox 镜像版本。`platform/singbox` 适配层管的是"配置 + 另一个容器"，不是进程 spawn。
- **nftables / TPROXY 在 core 容器里执行。** core 容器带 `cap_add: NET_ADMIN`、挂 docker.sock，直接操作宿主机的 nftables 和策略路由；不做独立的特权 sidecar（多一个协调点，状态同步更复杂）。`platform/netfilter` 在 core 进程内调用。
- 浏览器使用 `/api/v1/*` 与 `/ws/*`，不接触 Docker socket、sing-box 控制端口或管理凭据。开发模式下 Go 默认监听 `127.0.0.1:8080`，Next 通过 `GATEWAY_CORE_URL` 转发；容器部署时同源公开入口面向受信客户端，远程接入使用 HTTPS，不将面板和控制端口暴露到公网。
- 代码已按接口模块拆分，结构、解耦规则和模块总表见 [后端大纲](backend-outline.md)：`internal/api/<资源>/` 一个资源一个包，`internal/app` 是唯一组装点，共享能力在 `httpx`、`session`、`logbuf`、`eventbus`，持久化和系统适配放在 `store`、`platform/{singbox,docker,netfilter}`。领域服务依赖窄接口，测试可注入替身；替身不能用作真实模式数据源。调用系统工具使用参数数组，不拼接 Shell 命令。
- sing-box 固定并记录受支持的镜像版本；控制 API 只供 core 在受控网络内访问。不要第一版就做内核下载、自动升级或支持所有发行版。
- 本地联调使用 Windows 的 `dev.bat` 或 macOS/Linux 的 `dev.sh`，用于验证管理 API、配置生成和 UI。容器分流与 DNS 在隔离的 Linux Docker 环境验收，使用独立的 Docker socket、测试网络和容器。

## 4. HTTP、会话与界面合同

| 范围 | M1 合同 | 验收要求 |
|---|---|---|
| 健康 | `GET /healthz` → `{ok:true}`；只表示 Go 进程就绪 | 不等同于 sing-box 或 Docker 健康 |
| 初始化 | `GET /api/v1/setup/status` 公开，返回 `initialized`、`hasPassword`、`version`、`panelOnly:true`。`POST /api/v1/setup/claim` 为首个浏览器签发 15 分钟有效的初始化 Cookie，其他浏览器收到 423。通过 `POST /api/v1/setup/admin` 提交密码和可选数据库。仅面板模式直接完成。网关模式轮换向导凭证，仅允许访问初始化所需接口，重启或过期后须验证原密码。成功应用配置后，`POST /api/v1/setup/complete` 携带当前 `snapshotId` 完成初始化并签发正式会话。 | 只有一个并发初始化能成功；已初始化不允许覆盖；没有默认管理员密码 |
| 认证 | `POST /auth/login`、`POST /auth/logout`、`GET /auth/me`、`POST /auth/password`、`GET /auth/sessions`、`DELETE /auth/sessions/:id`，均在 `/api/v1` 下 | 除显式公开路由外，Go 验证会话；会话重启后失效，管理员凭据重启后仍有效；登出、改密码或吊销后，客户端不会在登录和仪表盘之间反复跳转 |
| 概览 | `GET /api/v1/overview` 在面板模式返回 `{panel:{version,uptimeSec}}` | 显示 Go 状态；不把未接入的流量或容器统计伪装成 0 |
| 日志 | `GET /ws/logs` 升级为 WebSocket，发送符合 `logLineSchema` 的对象或批次 | Origin 与会话有效才允许升级；验证撤销、断开和重连，禁止向无效会话继续发送 |
| 未接入 | 受保护接口先鉴权，再返回结构化 `501 NOT_IMPLEMENTED`；错误包络为 `{error:{code,message,details?}}` | 不返回 Mock，不返回假成功；浏览器不会持续请求已经知道不可用的模块 |

Cookie 使用 `dockferry_session`、`HttpOnly`、`SameSite=Strict`、`Path=/`；非回环必须通过 HTTPS 并设 `Secure`。对写请求及 WebSocket 握手校验显式配置的 `DOCKFERRY_WEB_ORIGIN`（含协议、有端口则含端口，不带路径）；不依赖转发后的 Host，也不信任客户端自报的转发 IP。管理员密码使用带盐的 KDF；不在响应、日志、测试截图或配置导出中暴露凭据、会话值或节点密钥。首次初始化仅在受信入口开放，不能让访问者抢先设置管理员。M1 的会话只驻留内存，窗口、过期与限流在测试中明确覆盖。Next 的页面跳转只用于交互，不能替代 Go 授权。

M1 复用现有 `panelOnly` / 概览联合类型。M2 起采用**按能力启用**：在不破坏 M1 格式的前提下增加服务端 `capabilities`（建议通过 `setup/status` 暴露，如 `proxyConfig`、`containers`、`dns`、`metrics`），按已实现且已验证的能力显示路由、操作和订阅；加前端兼容测试。不要因为有一个网关接口就显示全量网关导航。`NEXT_PUBLIC_USE_MOCK=1` 才使用 Mock，构建或启动真实模式时禁用 Mock 路由。正式合同对数组用 `[]`、对允许为空的字段用 `null`，路径和方法以实际客户端为准（例如设置是 `PATCH /settings`，会话撤销带 ID）。

节点 CRUD 响应将协议凭据脱敏为空字符串。同协议 PATCH 省略凭据或提交空字符串时保留原值，提交非空值时替换。可选凭据可用 `null` 显式清除。切换协议时提交新协议所需的凭据。

## 5. 持久化与配置应用（M2 起）

- **M1：** `DOCKFERRY_DATA_DIR/admin.json` 仅存管理员盐和密码派生值。文件写入失败不能签发会话或把系统标为已初始化；非共享目录、单实例使用，改密码验证替换已有文件的行为。不要把数据库迁移和 M1 联调绑在一起。
- **M2：** 使用 SQLite 持久化版本化配置；选支持 Windows/Linux 的 driver，在实施时锁版本。建议表：`config_revision`（已应用配置及快照）、`config_draft`（草稿、基于的修订号和变更列表）、`apply_job`（阶段、当前/目标配置版本及失败原因）。独立管理身份与订阅/节点密钥；定义清晰的导出范围和脱敏规则。自动迁移需可重复验证，不能在打开数据库失败时静默重置。 表结构已落地，见 [数据模型](data-model.md)。
- **草稿：** 节点、策略组、规则和配置型 DNS 修改只写草稿；读取 diff 不触发应用。稳定 ID 和显式顺序分别存储，验证重复名、悬空引用、循环、非法协议配置。并发写入基于修订号检测冲突，不覆盖较新的草稿。
- **应用：** 串行执行：锁定草稿修订 → 生成候选文件 → `sing-box check` 校验 → 记录应用任务及之前的已应用版本 → 原子替换活跃文件 → 重载并确认内核可用 → 提交新版本并清除对应草稿。校验或重载失败时保留草稿；重载失败恢复旧文件并验证，恢复失败明确标为降级。数据库和系统操作不是一个原子事务；服务重启后必须能识别未完成任务并核对活跃版本，不把半应用状态报成功。快照恢复走同一条校验和应用路径。
- **立即生效操作：** 选择策略组成员、改变容器归属等，只在目标执行成功且检查到实际状态后报告成功；失败不留“数据库已成功、内核未变”的假状态。若修改也涉及草稿，必须声明合并规则并测试。
- **远程资源：** 订阅、规则集、过滤列表由 Go 获取，先定义允许的协议、私网访问政策、重定向校验、超时和大小上限；默认不访问本机/内部控制端口。用测试服务验收，不使用真实订阅或令牌。

## 6. 分阶段交付与验收

| 阶段 | 实现顺序 | 放行要求 |
|---|---|---|
| **M1 面板** | Go 启动 → 初始化/登录与凭据 → 概览/日志 → Next 联调 | 真实浏览器流程、直接与转发后的 REST/WS、Mock 回归；Go 重启后旧 Cookie 失效、凭据仍有效 |
| **M2 配置** | 存储与草稿 → 节点/订阅/策略组/规则/规则集 → sing-box 校验和应用 | 单元、合同与集成测试通过；合法配置可应用，非法/冲突/重载失败不破坏旧配置 |
| **M3 容器** | 只读发现与环境检查 → 独立网络测试 → 代理开关 → 自动加入和修复 | 只影响专用 `dockferry-net`；测试容器开关前后验证出站、现有端口/网络与回滚；不触碰 Tailscale 的规则优先级 5210–5270 / 路由表 52 |
| **M4 DNS** | 先上游和本地记录，再分流、FakeIP、过滤、缓存和查询日志 | 用测试容器验证真实解析结果；无上游/服务退出时行为明确；只操作项目管理范围，不改变宿主机或 LAN 设备的默认 DNS |
| **M5 监控** | 从内核采集，再做实时流和历史归档 | 区分断流、无数据与零流量；验证窗口/保留策略、重连/背压；`/ws/events` 未正式接入前不显示假事件 |
| **M6 运维** | 备份、恢复、版本管理、Token、访问限制、部署文档 | 干净环境安装与恢复；确认最小权限、数据卷、升级回滚；真实 NAS 操作另外确认 |

M3 初版不为受管网络启用 IPv6。必须验证同容器在其他网络仍可能存在 IPv6 路径的情况；未验证便不能宣称“全流量托管”或“不泄漏”。不自动重启用户已有容器，不全局清理宿主策略或防火墙。平台实际差异（Linux 权限、Docker 版本、nftables 和网络冲突）要作为检查或错误显式返回。

## 7. 本机启动和验证

前提：已安装并获准执行的 **Go 1.25+**、Node.js 20+、npm。首次获取海外依赖按本机网络规范使用代理。Windows PowerShell，分别开两个终端，从项目根目录执行：

```powershell
# 终端 1：后端；第一次联调建议使用全新的测试数据目录
$env:DOCKFERRY_DATA_DIR = Join-Path $env:TEMP ('dockferry-m1-' + [guid]::NewGuid())
$env:DOCKFERRY_WEB_ORIGIN = 'http://localhost:3000'
go run .
```

```powershell
# 终端 2：前端；有 node_modules 可直接启动
$env:NEXT_PUBLIC_USE_MOCK = '0'
$env:GATEWAY_CORE_URL = 'http://127.0.0.1:8080'
npm.cmd --prefix web run dev -- --hostname localhost
```

打开 `http://localhost:3000`，不要混用 `127.0.0.1:3000`（浏览器 Origin 不同）。Go 直接健康检查 `GET http://127.0.0.1:8080/healthz`，经 Next 检查 `GET http://localhost:3000/api/v1/setup/status`。换前端端口或主机名，要同步 `DOCKFERRY_WEB_ORIGIN`。验证重启时重用同一测试数据目录。Mock 回归时停止真实模式的 Next dev，设置 `NEXT_PUBLIC_USE_MOCK=1` 后重启前端，打开新的浏览器上下文，不要求启动 Go。生产构建时在 `next build` 前提供反代地址和模式，不能假定替换运行时环境变量就会重写已构建的路由。

**本地联调一键启动**。在项目根目录运行 `./dev.sh`（macOS/Linux）或 `dev.bat`（Windows），同时启动后端和前端。`core`、`web`、`mock` 用于单独启动后端、连接已有后端的前端或 Mock 前端。Windows 默认模式将后端日志写入 `dockferry-core.log` 和 `dockferry-core.err.log`。启动配置写在 `conf.yaml`（首次运行会从 `conf.example.yaml` 复制，不进 git）：`dev`、`addr`、`origin`、`data_dir`；相对的 `data_dir` 按配置文件所在目录解析，未知字段直接报错。优先级是环境变量 > `conf.yaml` > 默认值，`DOCKFERRY_CONFIG` 可指定其他配置文件。数据库连接串仍只走 `DOCKFERRY_DB_*` 环境变量。启动日志会打印实际使用的配置文件和 `dev: true/false`。

**API 调试台（开发模式）：** 在 `conf.yaml` 里设 `dev: true`（或启动时加 `DOCKFERRY_DEV=1`），然后打开 `http://localhost:3000/api/v1/_debug`（经 Next 转发，和面板同源，复用面板的登录 Cookie）。页面列出全部路由（已实现 / 公开 / 占位阶段），可填路径参数和 JSON 请求体发请求、连接 `/ws/*`、复制 curl，历史存在浏览器 localStorage。调试台不绕过鉴权，也不放宽 Origin 校验；从 `127.0.0.1:8080` 直接打开时只有 GET 可用，页面会给出提示。开发模式还会在终端为每个请求打印一行：方法、路径（不含查询串）、状态码、耗时和匹配到的路由（含模块和占位阶段，被 Origin 拒绝的也会标出）。未开启开发模式时这两个地址不存在（和其他未知 `/api/v1` 路径一样先鉴权再 501）。

实现模型提交前运行 `go test ./... -count=1`、`go vet ./...`、`npm.cmd --prefix web run typecheck`、`npm.cmd --prefix web run lint`、`npm.cmd --prefix web run build`；有受支持的 race 工具链时补 `go test -race ./...`。基线目前只有前端类型和 ESLint 的运行记录。用 [计划表](backend-integration-plan.md) 记下已通过的验证；没跑的保持未勾选。
