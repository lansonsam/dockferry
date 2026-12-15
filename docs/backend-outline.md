# DockFerry 后端大纲

本文说明后端代码怎么组织、模块之间怎么解耦和协作，并列出全部接口模块和路由的现状。实现细节和验收要求见 [后端设计](backend-design.md)，进度见 [接入计划](backend-integration-plan.md)。

## 1. 目录结构

```text
main.go                     入口：读环境变量 → app.New → 启动/优雅关闭 HTTP
internal/
├── app/                    唯一的组装点：创建共享服务、注入各模块、挂载路由（含集成测试）
├── httpx/                  共享 HTTP 工具：JSON 读写、错误包络、Router（默认鉴权、Bearer 令牌、SessionOnly）、来源过滤、Planned 占位、实时频道 WSConn
├── session/                管理员凭据（PBKDF2）+ 内存会话 + 登录限流
├── logbuf/                 日志环形缓冲，任何模块写，/ws/logs 读
├── eventbus/               进程内事件总线，模块间异步协调
├── devtools/               开发模式（DOCKFERRY_DEV=1）的 API 调试台 /api/v1/_debug，不进路由表
├── store/                  SQLite / PostgreSQL 持久化：草稿、修订、应用任务、各资源表（见 data-model.md）
├── platform/               全部是 Docker 容器部署形态下的适配（见 backend-design.md §3）
│   ├── singbox/            （M2）生成配置、`sing-box check`、作为 core 的子进程启动 / 重启 / 回滚、Clash API（部署形态见 backend-design.md §3 的“实际落地”）
│   ├── docker/             （M3）Docker Engine API：容器、dockferry-net、固定地址接入、事件流
│   └── netfilter/          （M3）在 core 容器内（NET_ADMIN）直接操作宿主机 nftables / 策略路由
├── gateway/                （M3）容器分流编排：网络状态 / 修复、加入移出、自动加入、重建后接回、环境检查、来源 IP → 容器名
└── api/                    接口模块：一个文件夹 = 一组接口 = 一个 Go 包
    ├── health/  setup/  auth/  overview/  logs/            M1（已实现）
    ├── settings/ egress/ nodes/ subscriptions/ groups/
    │   rules/ rulesets/ config/ snapshots/ core/            M2
    ├── containers/ network/                                 M3
    ├── dns/{servers,rules,records,filters,settings,querylog}/  M4
    ├── connections/ traffic/ events/                        M5
    └── tokens/ access/ backup/                              M6
```

"一个接口一个文件夹"按**资源**划分，不按单条路由划分。例如 `nodes/` 管 `/nodes` 下的全部 8 条路由。这样同一资源的校验、类型和存储逻辑放在一起，模块数量和前端 `web/lib/api/*` 的分组一一对应。

## 2. 解耦规则

1. **模块之间互不 import。** `internal/api/*` 只能 import `httpx`、`eventbus`、`logbuf`、`session` 这类共享包，以及 `store`、`platform/*` 等基础包。`TestAPIModuleBoundaries` 检查跨资源导入，覆盖嵌套的 DNS 模块和不同平台的源文件。
2. **依赖在模块里声明，在 app 里注入。** 每个模块在自己的包里定义它需要的最小接口，例如 `setup.Admin`、`logs.Source`、`auth.Events`，由 `internal/app/app.go` 的 `modules()` 传入具体实现。这个函数就是全系统唯一的接线图。
   - `internal/app/http.go` 的 `mountHTTP` 负责鉴权、来源过滤、WebSocket 和路由挂载。路由测试直接核对实际挂载的模块，避免重复构造配置应用器。
   - 规则集、订阅和 DNS 过滤列表共用当前面板的下载函数。生产入口 `New(cfg)` 使用 `netfetch.Fetch`，采集周期由 `traffic.NewCollector` 提供默认值。集成测试通过包内的 `newApp` 为单个实例注入替身或缩短采集周期。
3. **每个模块只暴露两样东西：** `Name()` 和 `Mount(*httpx.Router)`。模块内部怎么拆文件（`handler.go`、`service.go`、`types.go`、`*_test.go`）由模块作者自己决定。
4. **默认鉴权。** `r.Handle` 注册的路由自动要求登录（会话 Cookie 或 `Authorization: Bearer` API Token）。公开路由必须显式用 `r.Public`，目前有 9 条：`/healthz`、`/version`、`/api/v1/version`、setup/status、setup/claim、setup/admin、setup/complete、auth/login、auth/logout。
   - **首次初始化**。读取状态不占用向导。首次打开向导时浏览器向 `POST /api/v1/setup/claim` 领取 15 分钟有效的 HttpOnly、SameSite=Strict Cookie。刷新时原浏览器续期，其他浏览器领取或提交返回 423 `SETUP_IN_PROGRESS`。凭证缺失且无人持有或凭证过期时，直接提交返回 403 `SETUP_TOKEN_REQUIRED`。通过 `POST /setup/admin` 提交密码和可选数据库。仅面板模式直接完成。网关模式轮换向导凭证，仅允许访问初始化所需接口，重启或过期后须验证原密码。成功应用配置后，`POST /setup/complete` 携带当前 `snapshotId` 完成初始化并签发正式会话。
   - **部署边界**。凭证摘要保存在单个后端进程内，重启或超时后可以重新领取。首次访问者仍可领取，部署时应限制未初始化面板的访问范围。同一浏览器配置下的标签页共享 Cookie。
   - **首屏导航**。初始化后，`setup/status` 返回与概览共用的 `features` 列表。Next 代理将列表传给服务端布局，实时概览返回后再更新。该列表仅用于展示，不参与接口权限判断。
   - **API Token：** read 只允许 GET / HEAD（含 WebSocket 握手），write 允许全部方法。`r.SessionOnly` 注册的路由只接受浏览器会话，任何令牌都 403 `TOKEN_FORBIDDEN`：令牌管理、访问控制、改密码、会话列表 / 踢出——令牌不能给自己续命或提权、不能把管理员锁在外面、不能接管管理员账号。只带 Bearer、不带 Cookie 的写请求不校验 Origin（浏览器跨站加不了 Authorization 头）；带 Cookie 的仍校验。
   - **访问控制：** app 用 `httpx.ClientGate` 包住全部请求（`/healthz` 除外），按 access 设置的网段放行。默认只看 TCP 对端；对端在启动配置 `trusted_proxies`（`DOCKFERRY_TRUSTED_PROXIES`）里时才读 `X-Forwarded-For`，从右往左跳过受信代理取客户端地址。
5. **先占位、后实现。** 还没做的接口用 `r.Planned("M2", ...)` 注册：先鉴权，再返回 `501 NOT_IMPLEMENTED`，`details` 里带 `{module, milestone}`。实现某条路由时，把它从 `Planned` 移到 `Handle`。`TestPlannedRoutes` 会检查所有占位路由的行为。

### 存储、网关与配置应用

- `app/storeproxy.go` 在每次操作时向 Manager 获取当前连接。资源模块通过自己的窄接口使用 `resourceStore`。普通查询、返回修订的写入、无返回值的写入分别使用 `withDB`、`withRevision` 和 `execDB`，特殊返回值通过 `currentDB` 获取连接。
- `gateway` 共享同一个 Service 和互斥锁。`network.go` 负责网络设置与修复，`containers.go` 和 `proxy.go` 负责容器查询与接入，`autojoin.go` 处理自动加入规则，`reconcile.go` 负责启动和事件对账，`resolver.go` 与 `check.go` 分别负责地址解析和环境检查。
- `api/config/apply.go` 串行编排手动应用与快照恢复。`candidate.go` 准备一致性快照并调用生成器，`validate.go` 统一内核校验，`commit.go` 负责修订提交事务，`rollback.go` 在重载或提交失败时恢复旧配置。`recover.go` 处理进程中断后的恢复。

## 3. 协作方式

| 场景 | 机制 | 例子 |
|---|---|---|
| 同步调用另一个领域的能力 | 调用方定义窄接口，app 注入实现 | `snapshots` 恢复快照时，调用由 app 注入的 `Applier`，这个接口由 `config` 的应用流程实现 |
| 通知"某事发生了" | `eventbus.Publish`，订阅方自己决定怎么处理 | `nodes` 写入草稿后发布 `config.draft.changed`，`config` 刷新待应用数，`events` 推给前端 |
| 写日志 | 通过模块的 `Logger` 接口写入 `logbuf` | 登录、改密码、应用配置 |
| 校验凭据 | Router 校验握手，`WSConn.Send` 和 `Ping` 复查原凭据 | 令牌被吊销后，即使请求还带有效 Cookie，也会以 1008 断开 |

### 实时频道与停机顺序

五个实时频道都用 `r.Handle(pattern, m.ws.Handler(m.stream))` 注册。由 `httpx.WebSockets` 在访问内核前检查 Origin，`Upgrade` 完成握手。带 Authorization 的连接在发送数据或心跳前重新查库，纯 Cookie 连接复查内存会话。空闲连接每 15 秒发一次心跳。面板日志和 DNS 查询日志共用 `StreamBatches`，DNS 合并 200 毫秒内的更新，每帧最多发送最新 500 条。

收到退出信号后，`main.go` 先停止接收 HTTP 请求，给在途请求 5 秒收尾。超时则关闭剩余 HTTP 连接。已升级的 WebSocket 由 `App.Close` 单独通知并等待退出。网关、DNS 配置订阅和流量采集器共享取消信号，采集器用独立超时写入最后一批数据。所有后台任务退出后才关闭数据库。

**多人或多模型并行开发时**：每人负责一个或几个 `api/*` 文件夹，以及该模块的 `store` 表和测试。`internal/app/app.go`、`go.mod`、`eventbus` 主题清单这几个共享文件由协调者汇总，避免同时修改同一个文件。

### 事件清单（`internal/eventbus`）

| 主题 | 发布方 | 订阅方 |
|---|---|---|
| `config.draft.changed` | nodes、subscriptions、groups、rules、rulesets、settings、dns/*、backup | config、events |
| `config.applied` / `config.apply.failed` | config、snapshots | events、overview、DNS 前端（app 内重载记录 / 规则 / 设置） |
| `subscription.refreshed` | subscriptions | events |
| `ruleset.refreshed` | rulesets | events |
| `dns.filter.refreshed` | dns/filters | events |
| `container.changed` | containers、network | events、overview |
| `core.state.changed` | core | events、overview |
| `session.revoked` | auth | events 立即复查，其他频道在下次推送或心跳时复查 |

## 4. 模块总表

✅ 已实现　⏳ 占位（返回 501）

| 模块 | 阶段 | 路由 | 状态 | 依赖 |
|---|---|---|---|---|
| `health` | M1 | `GET /healthz` | ✅ | 无 |
| `setup` | M1 / M3 | `GET status`、`POST claim`、`POST complete`；`POST check`、`POST network`（要登录） | ✅ | session、logbuf、gateway、singbox |
| `auth` | M1 | login、logout、me、password、`GET sessions`、`DELETE sessions/{id}`（后三条 SessionOnly） | ✅ | session、logbuf、eventbus |
| `overview` | M1 / M3 | `GET /overview`：网关可用时返回网关形状，否则面板形状 + features | ✅ | app 聚合的 Gateway（内核、gateway、traffic_stats、DNS 前端） |
| `logs` | M1 | `GET /ws/logs` | ✅ | logbuf、httpx.WebSockets |
| `settings` | M2 | `GET`、`PATCH /settings` | ✅ 草稿 | store |
| `egress` | M2 | `GET /egress-ip` | ✅ | singbox |
| `nodes` | M2 | CRUD、import、delay、export（8 条） | ✅ | store、singbox |
| `subscriptions` | M2 | CRUD + `{id}/refresh`（6 条） | ⏳ | store、远程拉取 |
| `groups` | M2 | CRUD、order、`{id}/selected`、`{id}/delay`（8 条） | ✅ | store、singbox |
| `rules` | M2 | CRUD、order、test（7 条） | ✅ 草稿及预演 | store |
| `rulesets` | M2 | CRUD ✅；`{id}/refresh` 支持 JSON 源文件与二进制（内核校验）、代理出站 | ✅ | store、远程拉取、singbox |
| `config` | M2 | pending（GET/DELETE）、apply、current、override（GET/PUT）、check | ✅ | store、singbox |
| `snapshots` | M2 | list、create、delete、`{id}/diff`、`{id}/restore` | ✅ | store、config.Applier |
| `core` | M2 | `GET /core`、restart、geo-update ✅；upgrade ⏳（第一版不做内核下载） | 部分 | singbox、store |
| `containers` | M3 | list、get、`{id}/proxy`、`{id}/restart` | ✅ | gateway、Monitor（流量采集器 / 内核连接 / traffic_stats）、DNSLog（DNS 前端） |
| `network` | M3 | GET/PUT、repair、auto-join（GET/PUT） | ✅ | gateway（`internal/gateway`：docker + netfilter + store） |
| `dns/servers` | M4 | CRUD + `{id}/test`（6 条，真实解析，失败延迟为 null） | ✅ 草稿 | store、内核拨号 |
| `dns/rules` | M4 | CRUD + order（6 条） | ✅ 草稿 | store |
| `dns/records` | M4 | CRUD + import（6 条） | ✅ 草稿 | store |
| `dns/filters` | M4 | CRUD + `{id}/refresh`（6 条） | ✅ 立即生效，不进草稿 | store、远程拉取、DNS 前端 |
| `dns/settings` | M4 | config（GET/PATCH，草稿）、stats、cache（GET/DELETE，立即） | ✅ | store、DNS 前端 |
| `dns/querylog` | M4 | `GET /ws/dns` | ✅ | DNS 前端、httpx.WebSockets、gateway.NameByIP |
| `connections` | M5 | `DELETE /connections/{id}`、`DELETE /connections`、`GET /ws/connections` | ✅ | singbox、gateway.NameByIP |
| `traffic` | M5 | `GET /traffic/history`、`GET /ws/traffic`；后台 `Collector` 按小时归档 traffic_stats | ✅ | singbox、store、gateway.NameByIP |
| `events` | M5 | `GET /ws/events` | ✅ | eventbus |
| `tokens` | M6 | `GET`/`POST /auth/tokens`、`DELETE /auth/tokens/{id}`（SessionOnly）；同时是 Router 的令牌校验器 | ✅ | store |
| `access` | M6 | `GET`/`PUT /auth/access`（SessionOnly）；同时是最外层来源过滤、登录限流次数 | ✅ | store、session、trusted_proxies |
| `backup` | M6 | `GET /export`（始终脱敏）、`POST /import`（事务导入为草稿） | ✅ | store、nodes.SecretKeys、eventbus |

共 30 个模块、121 条路由，其中 120 条已有实现（只剩 `POST /core/upgrade` 返回 501；2026-12-09 统计）。REST 路径都在 `/api/v1` 下（`/healthz` 和 `/ws/*` 除外）。各接口的请求和响应结构以 `web/lib/api/*.ts` 和 `web/schemas/*.ts` 为准。

## 5. 新增或实现一个接口的步骤

1. 在 `internal/api/<资源>/` 里写 handler，把对应路由从 `r.Planned(...)` 移到 `r.Handle(...)`（公开路由用 `r.Public`）。
2. 需要外部能力时，在本包里声明一个窄接口，比如 `type Repo interface{ ... }`，然后在 `app.modules()` 的 `New(...)` 调用里注入实现。
3. 会影响其他模块的改动，通过 `eventbus` 发布事件。新主题要同时登记到 `eventbus.go` 和本文的事件表。
4. 在模块目录下写单元测试；跨模块的流程测试放在 `internal/app`。
5. 运行 `go vet ./...` 和 `go test ./... -count=1`，然后在 [接入计划](backend-integration-plan.md) 里勾选已通过的验收项。
