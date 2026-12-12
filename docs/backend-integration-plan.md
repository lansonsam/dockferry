# DockFerry 前后端接入计划

每项通过验收后勾选；写完代码但没有跑过验收的事项保持未勾选。执行与分工见 [后端设计](backend-design.md)，独立验收见 [审查指南](backend-review-guide.md)。接口以 `web/lib/api`、`web/schemas` 为准；功能范围参考 [前端设计文档](frontend-design.md)。

## M1 · 面板接入

- [x] **M1-01** 盘点前端 API、WebSocket 和 Mock，在仓库根目录写入 Go 模块和 HTTP 服务代码。
- [x] **M1-02** 完成后端设计、三模型分工、审查指南和本地启动说明。
- [x] **M1-03** 前端 `typecheck` 和 `lint` 通过（ESLint 0 错误、9 条警告）。
- [x] **M1-04 · A** 运行 Go 编译、测试和 `vet`；检查 `/healthz`、JSON 错误、Origin 与未授权保护。
- [x] **M1-05 · A** 验证初始化、登录、改密码、会话撤销及限流；重启后管理员凭据有效，旧会话无效。
- [x] **M1-06 · B** 用真实 Go 服务完成浏览器验收：首次进入 → 初始化 → 仪表盘 → 日志 → 安全设置 → 退出 → 重新登录；验证 HTTP/WS 转发、旧 Cookie 和未接入页面。
- [x] **M1-07 · B** 验证真实模式生产构建与独立的 Mock 回归；Mock 不需要 Go，真实模式不调用 Mock。
- [x] **M1-08 · C** 按审查指南独立核验证据，解决阻断项后给出放行结论。

**M1 验收记录（2026-11-24）：** Go 1.27.4 下 `go build`、`go vet`、`go test ./... -count=1`（`panel_test.go`，16 项）全部通过，生产代码没有改动。真实 Go + Next dev 和生产构建（`next start`）都在浏览器里走完了全流程：初始化、仪表盘、日志 WS 经 Next 转发、改密码、退出、重新登录、Go 重启后旧 Cookie 回到登录页且不循环、另一会话被撤销后跳回登录页、18 个未接入页面不显示假数据也不轮询 501、真实模式没有请求 Mock。Mock 回归不依赖 Go。typecheck 通过，lint 0 错误、9 条警告。
**未运行 / 遗留：** `go test -race`（本机没有 gcc，cgo 不可用）；生产冒烟时出现过一次网络日志里找不到对应请求的会话撤销，怀疑是有人在可见的测试浏览器里手动点了，未复现；登录和改密码在持有 `p.mu` 时跑 PBKDF2，并发时会让其他请求等待（建议，不阻断）；`next build` 之后直接 `next dev` 会反复热更新，需要先删掉 `web/.next`。

## 网关功能

- [x] M2 · 节点、订阅、策略组、规则、规则集、配置草稿及 sing-box 校验与应用。
- [x] M3 · Docker 环境检查、代理网络、容器清单、代理开关与自动加入规则。在 Linux 上验证出口流量。
- [x] M4 · DNS 上游、分流、FakeIP、本地记录、过滤、查询日志与缓存。
- [x] M5 · 真实流量、连接、DNS 与 sing-box 日志，验证实时和历史数据。
- [ ] M6 · 常规设置、备份、快照与回滚、内核管理、API Token、访问控制和部署验收。（只剩 `POST /core/upgrade` 501：部署形态下升级 = 换镜像）

**M3 容器分流 + 部署 + NAS 实机验收（2026-12-09）**

- **部署形态（与设计文档的差异）：** sing-box 不单独起容器，作为 core 的子进程运行。core 容器 `network_mode: host` + `NET_ADMIN`/`NET_RAW`，挂 docker.sock，直接改宿主机 nftables / 策略路由；web 容器也是 host 网络。两者只监听回环（core `127.0.0.1:18090`，web `127.0.0.1:3088`），远程访问用 `ssh -L 3088:127.0.0.1:3088 <host>`（Origin 规则要求非回环必须 HTTPS，不放宽）。文件在 `deploy/`：`core.Dockerfile`（alpine + nftables + iproute2，必须用 **musl 版** sing-box，官方 glibc 版带 cronet 在 alpine 上跑不起来）、`web.Dockerfile`（`GATEWAY_CORE_URL` 构建时写进 rewrites、运行时给 proxy.ts 校验会话，两处都要）、`compose.yaml`、`deploy.sh`（本机交叉编译 + Next standalone → tar 经 ssh 传到目标机 → 目标机 `docker build`，apk 经 `ssh -R` 反向隧道走本机代理）。数据在目标机 `/opt/dockferry/data`。
- **数据流：** 受管网络 `dockferry-net`（bridge，172.30.0.0/24，网桥名固定 `df0`，标签 `dockferry.managed=true`，不启用 IPv6）。加入 = `docker network connect` 带固定地址和 `GwPriority 100`（Engine API 1.48+），默认路由切到 df0，原网络和端口映射保留。nft 表 `inet dockferry`：df0 进来的 53 端口 → DNS 前端（`dns_listen` 端口），私网 / CGNAT / 组播放行，其余 TCP/UDP → TPROXY 到 sing-box 的 tproxy 入站，**之后兜底 drop**；策略路由 `fwmark 0x1d0 iif df0 lookup 233 priority 5100`，表 233 `local default dev lo`。
- **NAS 实测修复的两个关键问题：**
  - 策略路由必须带 `iif df0`：Tailscale 把 `net.ipv4.conf.all.src_valid_mark` 设为 1，反向路径校验带着标记查到表 233 的 local 路由，容器源地址被当成本机地址按 martian 丢弃（SYN 进了 TPROXY 却到不了 INPUT）。限定 iif 后反查（iif=lo）不命中。旧形式的本项目规则自动替换，别人的规则仍拒绝覆盖。
  - fail-closed：core 停止时 tproxy 找不到套接字、规则不生效，包落到宿主机路由直连出去；现在兜底 drop，代理容器断网而不是泄漏。
- **其他：** 容器指定出站生成 `source_ip_cidr → 出站` 路由规则（记草稿）；容器被 compose 重建（新 ID 同名）后按记录的固定地址接回；core 启动时用活跃配置自动拉起内核并对账；`gateway.NameByIP` 注入流量归档、`/ws/connections`、DNS 前端日志，容器页的速度 / 24h 流量 / 连接 / 最近 DNS 都按容器名聚合。仪表盘在网关可用时返回网关形状（内核、模式、容器数、今日 / 本月直连与代理流量、连接数、DNS 统计、Top 5）。
- **实时速度：** sing-box 的连接计数成批更新（约 2–3 秒一跳），`/ws/connections` 改按 3 秒窗口、容器速度按 6 秒窗口算，否则界面大部分时间显示 0。
- **NAS 实机验收（Ubuntu 24.04 / kernel 7.0 / Docker 29.10 / nft 1.0.9 / sing-box 1.14.8 musl，SQLite，106 个 anytls 节点）：**
  - 基础验收 26/26：初始化、导入、策略组、规则集经代理刷新、应用、测速 106/106、selector、出口检测（直连 CN / 代理 JP）、geo-update、快照 / diff / 恢复、内核重启、加载失败回滚 + 草稿保留。
  - 容器分流 38/38：环境检查全 pass（含 Tailscale 识别）、创建网络后 nft / 策略路由 5 项检查全绿；测试容器加入前直连（CN）→ 加入后经代理（HK）；指定出站「香港」记草稿、应用后生效且不影响另一个容器；53 劫持（发往 8.8.8.8 的查询进了 DNS 前端）和 `dns: 172.30.0.1` 的容器在查询日志里按容器名显示；连接 / 实时速度 / 24h 流量 / 按容器的流量历史；重建后同地址接回且出站不变；停 core 时不泄漏（curl 超时）、启动后内核自动拉起并恢复代理；移出后恢复直连；`ip rule` 只新增 5100、Tailscale 表 52 不变。
  - 浏览器（经 ssh -L）：仪表盘、容器列表、代理网络、DNS 查询日志（实时推送、容器名）、实时连接（速率、出站链路）、流量统计（按容器堆叠），控制台无错误。
- **已知限制：** Docker 默认的内置 DNS（127.0.0.11）在宿主机命名空间转发，不经过 df0，所以没改 DNS 的容器查询不进 DNS 前端（解析照常可用，只是没有日志 / 过滤）；需要的容器设 `dns: 172.30.0.1`。ICMP 不经代理（直接转发）。受管网络不支持 IPv6。macvlan 未实现（返回 400）。会话在内存里，core 重启后需要重新登录。

**M6 进展（2026-12-09）：** API Token、访问控制、备份导出 / 导入从 501 改为真实实现（部署不在本次范围）。
- **tokens：** 令牌 `dft_<12 位十六进制前缀>_<43 位 base64url>`，库里只存前缀和整串 SHA-256，恒定时间比较，明文只在创建响应出现一次；最多 50 个。Router 接受 `Authorization: Bearer`：read 只允许 GET / HEAD（含 WS 握手），write 允许全部；令牌管理、访问控制、改密码、会话管理是 SessionOnly 路由，令牌一律 403。Bearer 且不带 Cookie 的请求免 Origin 校验。last_used 每令牌每分钟最多写一次；吊销后下一次请求即 401。
- **access：** settings key `access`（运维设置，直接写入不进草稿）。除 `/healthz` 外所有请求按客户端地址过滤；默认只看 TCP 对端，配置 `trusted_proxies` 后才读 X-Forwarded-For（从右往左跳过受信代理）。保存时若新规则会挡住当前请求返回 400 `ACCESS_SELF_LOCK`；启用但网段为空 400。读规则失败按失败关闭（503）。`loginRateLimit` 接到 session 的连续失败锁定次数。
- **backup：** 导出 subscriptions、nodes、proxy_groups、rules、rulesets（含缓存）、dns_*、container_policies 与 settings 的 general / dns / autojoin，带 `format`、`version`、`schemaVersion`、`dockferryVersion`。始终脱敏：节点凭据、订阅地址置空，不导出 settings.override；从不导出管理员凭据、会话、API Token、连接串、access。导入在一个事务里替换出现的表并记一条草稿变更，任一行失败整体回滚，列名按真实列白名单；空凭据 / 空订阅地址保留同 ID（再按名称）现有记录的原值，没有原值的在 `warnings` 提示；container_policies、autojoin 跳过（立即生效的容器设置）。
- 前端：overview.features 加 `security`、`backup`，面板模式下放开 Token / 访问控制和备份页；导入结果的 warnings 以提示显示。
- 测试：store（令牌 CRUD、备份往返、坏数据回滚，PG 子测试在设置 `DOCKFERRY_TEST_PG_DSN` 时运行）、tokens（哈希校验、last_used 节流）、app（权限矩阵、Origin 规则、吊销、访问控制直连 / 受信代理 / 防自锁 / healthz、导出脱敏、导入往返与回滚、版本不兼容）。
- 未做：真实浏览器联调；`/ws/logs` 自己校验 Origin 和会话，令牌目前只能通过其他 WS 的握手鉴权；没有“包含密钥”的加密导出。

**结构调整（2026-11-30）：** 后端从根目录的扁平文件拆为 `internal/` 下的接口模块（见 [后端大纲](backend-outline.md)），M1 行为不变。原 16 项测试迁到 `internal/app/app_test.go`，其中限流窗口到期的检查移到 `internal/session`；另外新增占位路由合同测试。`go vet ./...` 和 `go test ./... -count=1` 通过。浏览器全流程没有重新跑。

**M2 进展（2026-12-01）：** 存储与草稿主干 + 节点 CRUD 落地：
- `internal/store`：通用错误（`ErrNotFound` / `ErrConflict` / `ErrUnavailable`）、草稿机制（`recordDraft` 在同一事务里推进 `draft_state.revision` 并写 `draft_changes`）、nodes 仓库（CRUD + 应用级重名检查，position 自增）。
- `internal/api/nodes`：5 条 CRUD 路由从占位转为实现，严格按 `web/schemas/node.ts` 校验 9 种协议（未知字段、小数端口、非法枚举/UUID 都 400）；PATCH 做 JSON 级合并（支持只发 `{enabled}`），import / delay / export 仍为 501 占位。
- 每次写操作发布 `config.draft.changed` 事件（负载含新 revision）。
- 测试：`internal/store`（CRUD、冲突不污染草稿、订阅级联删除）、`internal/api/nodes`（解码/合并/输出形状）、`internal/app`（端到端 CRUD、草稿记录、显式 null 拒绝）。`go vet` 与全部测试通过。
- 已知非本次引入的问题：`internal/app` 测试在 Windows 上偶发 `t.TempDir` 清理失败（`unlinkat … directory is not empty`，杀软/文件锁类 flake）；改动前基线约 2/8 次失败，改动后约 1/8 次，未加重。
- 未做：悬空引用防护（节点改名/删除时策略组成员引用）——groups 模块落地时在 config 校验阶段统一处理；浏览器联调未跑。

**M2 审查修复（2026-12-02）**

- 节点列表、详情和写操作响应均脱敏代理密码、认证 UUID、私钥、预共享密钥与混淆密码。同协议 PATCH 省略凭据或提交空串时保留原值，提交非空值时替换，可选凭据提交 `null` 时清除。表单、Zod 合同和 Mock 同步支持这些行为。
- PATCH 支持部分字段，切换协议会剔除旧协议字段。Alter ID 和带宽取消前端合同未声明的上限。
- PostgreSQL 在事务内锁定节点并复核写入字段。并发冲突时 API 重新读取并重试一次，仍冲突则返回 409。迁移 v3 增加节点名唯一索引，创建和更新在提交事务前回读节点，删除根据实际删除结果记录草稿。
- 容器部署边界见 [后端设计 §3](backend-design.md#3-服务边界)。Windows 启动器以子进程 PID 和启动时间核对后端、清理进程并传递前端退出码。两个隔离实例的并行测试通过。
- Go 串行全量测试、`go vet` 和前端类型检查通过。Lint 为 0 错误、9 条警告。真实 PostgreSQL 并发回归需设置 `DOCKFERRY_TEST_PG_DSN`，Linux 容器分流与 DNS 仍待隔离环境验收。

**M2 规则集与设置**

- 远程抓取由 core 直连已校验的目标。手动刷新支持直连 JSON 源规则集，检查文档结构后将原始内容和刷新状态写入同一草稿事务，响应中的 `validation: "structure_only"` 表示已完成结构检查。内核接入前，二进制校验和指定代理出站返回 501，源文件的内核兼容性在配置应用阶段校验。
- URL、格式或下载出站变化时，旧缓存失效。并发刷新用版本条件拒绝过期写回。引用统计按路由和 DNS 规则中的规则集字段计算。
- 全局设置在持有设置行写锁期间合并和校验，首次写入也使用同一个事务。

**M2 策略组与路由规则**

- 策略组、规则 CRUD 和重排已接入草稿。策略组选择和测速仍等待内核接入。
- `POST /rules/test` 预演草稿规则。未命中时落到 route.final「节点选择」（与生成器一致；2026-12-08 分流实测前是回退 `direct`，与真实内核相反），出站链只展开已有选中成员的 selector，端口规则要求输入显式带端口。GeoSite、GeoIP 和规则集用规则集的本地缓存展开评估（2026-12-09 起，缓存内容见 data-model.md 的 rulesets 行）；未缓存或无法完整评估（如域名解析不出 IP）时按「无法验证」处理——不会因取反而成为命中，整条结果的 `inconclusive` 如实提示「走默认出站」只是猜测。返回的规则索引从 0 开始。
- 节点创建和 PATCH 要求端口、Alter ID、带宽和 MTU 字段使用 JSON 数字。

**M2 订阅、分享链接与配置应用（2026-12-05）**

- 订阅 CRUD 与手动刷新已接入：core 直连校验后的订阅地址，解析出的节点写入草稿事务；节点分享链接导入导出（`/nodes/import`、`/nodes/export`）由 501 转为实现。订阅的存储同时覆盖 SQLite 与 PostgreSQL 方言，但 PG 路径未经真实数据库验证。
- 配置模块落地：草稿生成（`GET /config/pending`）、校验、应用（`POST /config/apply`）、当前配置与 override 读写、丢弃共 7 条路由。应用流程先校验再重载内核，失败保留草稿，可回滚则回滚并报失败，无假成功；`apply_jobs` 记录每次应用。
- 验证（SQLite + 假内核/替身进程）：`go build`、`go vet`、`git diff --check`、前端 typecheck 通过，lint 0 错误 9 条警告（与 M1 基线相同）；`internal/app` 真实 HTTP 集成测试覆盖策略组/规则 CRUD、排序、`/rules/test`、规则集、订阅刷新、分享导入导出、配置应用/丢弃/恢复，其余包测试通过。Windows 下 `internal/api/config` 测试偶发 `t.TempDir` 清理失败（已知文件锁 flake，无断言失败）。
- 仍未验证 / 未完成：真实 sing-box 二进制的 check/apply/回滚（本机无二进制）；PostgreSQL 并发与订阅存储（未设 `DOCKFERRY_TEST_PG_DSN`）；节点测速、策略组选择与测速、快照 5 条、egress-ip、规则集二进制刷新与代理出站仍为 501。
- 审查遗留（已于 2026-12-08 修复，见下文）：内核重载成功后若草稿修订写入冲突，内核不回滚（注释声明为设计接受的非原子窗口，建议后续改为回滚或阻止并发草稿写入）；`internal/app` 中 `clashAPIFromEnv` 直接读环境变量，与「环境变量只在 main.go 读取」的约定不一致。因此 **M2 整项未达到验收，保持未勾选**。

**M2 审查遗留修复（2026-12-08）**

- 重载成功后提交修订失败（含应用期间草稿被并发修改）时，内核用旧配置回滚，任务标 `failed`；回滚失败或首次应用没有旧配置时标 `degraded`。重载前再核对一次草稿修订，check 期间草稿有变化就不碰内核。`internal/api/config` 新增 3 个测试覆盖这三种情况。
- sing-box 路径与 Clash API 地址改由 `internal/conf` 读取（`singbox` / `clash_api`，环境变量 `DOCKFERRY_SINGBOX` / `DOCKFERRY_CLASH_API`），经 `app.Config.Singbox` 注入；`internal/app` 和 `platform/singbox` 不再读环境变量，`DOCKFERRY_SINGBOX_ARGS` 改为 `singbox.Options.Args`（只供测试替身进程）。
- `go vet ./...`、`go test ./... -count=1` 通过（Windows `t.TempDir` 清理 flake 重跑后通过）。M2 仍差真实 sing-box、PostgreSQL 验收和剩余 501，保持未勾选。

**M2 收尾（2026-12-08）：12 条 501 实现 11 条，upgrade 保留占位**

- **节点测速** `POST /nodes/delay`：经 Clash API 测出站延迟，并发限 8 路，测速参数用常规设置的 delayTestUrl / delayTimeoutMs（与 urltest 组同源）；结果写回 nodes.latency_ms / tested_at（-1 = 超时，接口里为 null）；停用节点和内核查询失败如实按超时记，不拖垮批量请求；不写草稿。
- **策略组选择/测速** `PUT /groups/{id}/selected`、`POST /groups/{id}/delay`：选择立即生效（不走草稿），先内核 Select 成功再落库 selected，不出现“库已选内核没变”的假状态；只有 selector 可手动选择；成员合法性按草稿态的有效成员列表预检，内核二次把关。组内测速覆盖 filter 匹配成员和嵌套子组，节点成员结果写回节点表。
- **出口检测** `GET /egress-ip`：直连查询不依赖内核；代理出口经内核 mixed 入站转发，内核未运行或查询失败时 proxy 为 null（合同允许），只有直连失败才 502。
- **快照 5 条**：list / create / delete / diff / restore。快照 = config_revisions 行，apply 产生的标 auto=true（修正了原来硬编码 false 的问题）；手动快照对当前草稿生成，不触碰内核，草稿无法生成合法配置时 422 不留残缺快照；diff 的 after 是最近应用修订；恢复走 config 的同一条校验和应用流水线（模块解耦：snapshots 声明窄接口，app 注入同一个 config.Module 实例）；草稿基线修订不允许删除。
- **内核管理** `POST /core/restart`、`/core/geo-update`、`GET /core` 的 singbox 段：restart 用活跃配置重启（内核换入过程已加锁串行化）；geo-update 刷新全部 geoip-/geosite- 二进制规则集（SRS 时代没有 .db 可更新），部分失败如实报明细不假成功；latestVersion 查 GitHub releases 缓存一小时（失败缓存五分钟）。`POST /core/upgrade` 按设计文档保留 501——第一版不做内核下载，容器模式升级 = 换镜像版本。
- **规则集二进制刷新与代理出站**（rulesets.go 两处行内 501）：binary 格式用 `sing-box rule-set decompile` 校验并统计规则数（validation: "kernel"，前端合同同步扩展）；非直连 detour 经内核的 fetch-in 回环 http 入站走 CONNECT（原 `tools connect` 方案已弃用，见下文验收），目标 IP 由 netfetch 解析并校验，重定向同样受公网访问限制。core 的 geo-update 复用 `RefreshOne` 刷新面板缓存；sing-box 的远程规则集按活跃配置独立更新。
- **内核实例单例化**：修复 app 装配里每个模块各建一个 singbox.Local 的问题——共享一个实例后 Running/Select/Delay 看到的才是同一个内核进程；内核生命周期加 procMu 锁，Apply/Restart/Stop 串行。
- 验证：`go vet ./...`、`go test ./... -count=1` 全部通过（Windows `t.TempDir` flake 重跑后通过），含替身内核集成测试：节点/组测速、selector 切换、快照全流程、内核重启、geo-update、二进制与代理出站刷新；`internal/platform/singbox` 和 `internal/netfetch`（HTTP 代理转发）新增单测。前端 typecheck 通过，lint 0 错误 9 条警告（与基线相同）；`rulesetRefreshSchema` 的 validation 扩展为 `"structure_only" | "kernel"`，web/mocks 同步。
- 仍未验证 / 未完成：真实 sing-box 二进制的 check/apply/测速/规则集校验（替身只模拟语义，rule-set decompile 的参数形式和 Clash API 响应细节未对照真实内核）；真实 PostgreSQL（未设 `DOCKFERRY_TEST_PG_DSN`）；`POST /core/upgrade` 保留 501（设计决策）；浏览器联调未跑。M2 保持未勾选。

**M2 真实内核验收（2026-12-08，sing-box 1.14.8 windows/amd64，SQLite）**

- 内核安装：官方 release zip，SHA256 与 GitHub 资产 digest 一致，放在本机工具目录，`conf.yaml` 的 `singbox:` 指向它。
- 真实内核通过：check → apply（106 个节点，1.3 s）→ 重载失败自动回滚（`ok:false` 并保留草稿）、`/core` 状态（pid / uptime / latestVersion）、`/core/restart`、节点测速与组内测速（106 个成员，105 个可达，中位数 224 ms，耗时约 12 s）、selector 切换（Clash API `now` 与面板一致；非法成员 400）、出口检测（代理出口与所选节点所在地区一致）、快照 create / list / diff / restore、`rule-set decompile` 校验真实 geosite-cn.srs（9680 条）。
- 对照真实内核修正：
  - 生成器：tproxy 入站只在 Linux 生成，Windows / macOS 上 sing-box 建不起监听。
  - 生成器：没有启用的 DNS 上游时补 `local`（系统解析器）作为 final，原来用 hosts 服务器兜底会让所有域名 NXDOMAIN。
  - 生成器：补 `route.default_domain_resolver`，取第一个直连上游，没有就用 `local`。sing-box 1.14 缺少这个字段直接拒绝启动；不选经代理的上游，避免解析代理服务器域名时绕成循环。mock 同步。
  - decompile 条目数改为逐字段累加。v1 规则集是一个平铺 rule，原来只数 `len(rules)`，geosite 会显示成 1 条。
  - `GET /version` 的 `singbox` 改为返回 `{version, running}`，原来是 M1 写死的 null 占位。
- **新增 anytls 协议**（订阅机场全量使用）：前端 schema、表单字段、Go 输入校验、凭据脱敏、生成器（TLS / ALPN / uTLS / insecure）、`anytls://` 分享链接导入导出、mock、调试台文档同步；空闲会话参数用 sing-box 默认值。新增 sharelink / nodes / config 单测。
- **规则集经代理刷新改走 fetch-in 入站**：`sing-box tools connect` 在 Linux（NAS 上 1.14.8 实测，第二次上传 `splice read: EAGAIN`）和 Windows（WSAENOTSOCK）都只能完成第一轮读写，TLS 握手过不去，弃用。生成器为每个非直连规则集 detour 生成一个回环 http 入站用户（`fetch-N`，密码是 `<数据目录>/singbox/fetch-token` 里的持久随机串），路由按 `auth_user` 送到对应出站，其余 fetch-in 流量 reject；面板用 HTTP CONNECT 经它拨号。真实内核下经「节点选择」刷新 geosite-cn 约 2 s。
- **`download_detour` 迁移到 `http_client: {detour}`**，`sing-box check` 不再有弃用警告。最低支持内核定为 **1.14**（`default_domain_resolver`、`http_client` 都依赖它）；启动时的版本检查尚未实现。
- **出口检测 502 不稳定**：根因是 api.ip.sb 对 Go 默认 UA（`Go-http-client`）返回 403，改用通用 UA；另外直连和代理任一成功就返回 200，失败的一侧为 `null`（`egressSchema` 两侧均 nullable，顶栏只在两侧都失败时隐藏）。测试里的 echo 服务模拟了 UA 403。
- **出口查询双源**：`EchoAPIs` 默认依次尝试 api.ip.sb 和 ipinfo.io（ipinfo 的 `country` 是两位代码，用 region 兜底地区名），前一个失败（403 / 429 / 超时）再用下一个，单个源超时 6 s；全部失败时错误里带每个源的原因。本机直连 ipinfo.io 实测已被限流 429，经代理正常。
- **分流实测（真实内核 + 真实流量，32/32）**：建「香港 / 日本 / 美国」组和 8 条规则（域名后缀、完整域名、IP 段、关键字拦截、逻辑与、规则集 geosite-cn、被前一条遮蔽的规则、停用规则），经 mixed 入站访问不同回显站点，用出口 IP 所在地区判断实际出站：全部与规则一致；final 落到「节点选择」；selector 切换即时改变出口；全局模式全部走「节点选择」，直连模式全部走本地出口。
  - 由此发现并修复：`/rules/test` 预演未命中时回退 `direct`，和真实内核（final「节点选择」）相反；Go、mock、界面文案一起改。预演仍不展开规则集内容，所以 geosite-cn 这类规则在预演里不命中，这一点在 trace 里如实说明。
  - 未覆盖：按容器分流（M3，需要 Linux 上的 Docker 网络和 tproxy，`/containers` 仍是 501）；DNS 分流（M4）。
- **长请求被断开**：`http.Server.ReadTimeout`（10 s）到期后后台读会取消请求 ctx 并断连，组内测速约 12 s 时客户端收到 connection reset。新增 `httpx.ExtendDeadline` 同时延长读写期限，用于测速、应用、重启、geo-update、规则集 / 订阅刷新、快照恢复，并有复现测试。
- **前端按模块解锁**：`/overview` 面板形态带 `features`（`proxies` / `settings` / `config`），侧栏、命令面板、页面守卫、待应用栏、顶栏出口按功能显示，不再全部显示「该功能尚未接入」。面板模式下不再请求 `/containers`。
- 浏览器联调里修的小问题：Geo 缓存为空时显示「未缓存 / 从未」，原来是「0 B / NaN 天前」；`/core` 的内核事件只放 `backend.history`，原来两边各给一份，前端合并后每条重复；内核重启后刷新顶栏出口。
- **真实 PostgreSQL（NAS，PG 16.16）**：验收脚本 26/26 通过；`go test ./internal/store` 的 PostgreSQL 用例通过。SQLite 同样 26 步通过。这 26 步覆盖初始化、导入 106 个 anytls 节点、应用、组内测速（104–105/106 可达）、测速写回、selector 切换、出口（代理出口与所选节点一致）、规则集经代理刷新、geo-update、快照 create / list / diff / restore、内核重启、加载失败自动回滚（内核仍在运行、草稿保留）、改回后重新应用。
- **浏览器联调（真实后端 + 真实内核）**：节点页 106 个节点测速后正常显示延迟，内核管理页重启、事件记录、Geo 缓存正常，策略组 / 路由规则 / 规则集 / 订阅 / 常规设置 / 配置文件页加载无报错。
- 仍未解决 / 已知行为：
  - 没有内核最低版本检查（低于 1.14 会在 check 阶段失败，但提示不友好）。
  - 面板重启后不会自动拉起内核，需要手动重启或重新应用；会话存在内存里，面板重启后要重新登录。
  - 快照恢复会把节点延迟清空（延迟存在节点行里），规则集面板缓存也会回到快照时的状态。
  - 订阅刷新只认分享链接 / base64，不解析 Clash YAML（这次验收在本地把 YAML 转成 `anytls://` 链接再走 `/nodes/import`）。
  - `/core/upgrade` 保持 501。
  - 常规设置页的 Select 在设置加载前是非受控的，React 有一条警告（已有问题）。
- 检查：`go vet ./...`、`go test ./... -count=1` 通过（Windows `t.TempDir` 清理 flake 重跑后通过）；前端 typecheck 通过，lint 0 错误 9 条警告（与基线相同）。M2 保持未勾选。

**M5 进展：连接、流量、事件（2026-12-09）**

- 内核侧：`platform/singbox/clash.go` 新增 `ClashClient`（`Connections`、`CloseConnection`、`CloseAllConnections`、`Traffic`），`Local` 包一层存活检查，内核未运行返回 `ErrNotRunning`。字段按 sing-box 1.14.8 实测：端口是字符串，`chains` 节点在前、规则命中的出站在后，`rule` 形如 `domain_suffix=[…] => route(proxy)`，`DELETE /connections/{id}` 对不存在的 ID 也回 204。
- `connections`：`/ws/connections` 每秒推 `connectionsSnapshotSchema`，速度由相邻两次快照差值算出（握手时的快照只作基线），`chain` 翻转为“出站 → 节点”，`rule` 去掉 `=> route(…)` 尾巴，`source` 由注入的 `ContainerResolver` 解析（现在为 nil，`source: null`）。`DELETE /connections/{id}` 先查快照，不存在回 404；`DELETE /connections` 可带 `{ids}`，`closed` 只数实际存在的连接。内核未运行 409 `KERNEL_NOT_RUNNING`，Clash API 失败 502 `KERNEL_API_FAILED`。
- `traffic`：`/ws/traffic` 转发内核 `/traffic`，读写分离，只保留最新一帧；`/traffic/history` 读 traffic_stats，24h / 7d / 30d / 12m 分别是 24 个整点、28 个 6 小时、30 天、12 个自然月（按服务器本地时区对齐），最多 5 个具名键 + “其他”，桶值为下载字节。范围内无数据时 `buckets: []`（前端“暂无流量数据”），有数据时没流量的桶为 0。
- 流量归档：`traffic.Collector` 随 App 启停，每 2 秒采样连接表、每 30 秒 UPSERT 一次（`ON CONFLICT … DO UPDATE`，两种方言同一写法），关闭时先采样一次再刷最后一批。维度键：container = 容器名，解析不到用来源 IP；node = `chains[0]`；outbound = `chains[末尾]`；归不到的记“未知”。消失连接的最后一段由内核总计余量按权重补上，采样间隙里开始又结束的短连接记“未知”；内核重启（`StartedAt` 变化或总计回退）丢弃旧状态，不产生负增量；采集器启动前已存在的连接只记基线，避免与上次运行重复。每小时清理 13 个月以前的数据。
- `events`：`/ws/events` 推送 `{topic, time, payload}`（前端新增 `systemEventSchema`、`useSystemEvents`、`events` 频道；mock 只在应用配置成功 / 失败时发事件，不定时造假事件）。`session.revoked` 不转发，只触发会话复查。
- 断流 / 零流量：内核未运行时 `/ws/connections`、`/ws/traffic` 握手 409，推送中途内核停止以 1013 关闭（前端进入重连状态），不推 0 冒充零流量。三个频道会话失效 1008、面板关闭 1001，读循环和内核流 goroutine 都随连接退出。
- 前端：`overview.Features` 加 `monitor`，`/monitor/connections`、`/monitor/traffic` 在面板模式下解锁。
- 测试：假 Clash API（httptest）覆盖快照解析、关闭、流量流与取消、未运行；采集器覆盖增量累加、基线、消失连接补增量、内核重启和总计回退、断流保留状态、写库失败重试、退出刷库；历史分桶和形状；`internal/app` 集成测试覆盖三个 WS 的 Origin / 未登录 / 内核未运行握手、推送、撤销后断开、关闭时 1001，以及 `/traffic/history` 各 range × groupBy；traffic_stats UPSERT 有 SQLite 用例，PostgreSQL 用例挂在 `TestPostgres` 下（本次没有 PG 环境，未跑）。
- 真实内核冒烟（`DOCKFERRY_SMOKE_SINGBOX=<sing-box.exe>`，`TestMonitorRealSingbox`，sing-box 1.14.8）：mixed 入站 → selector `proxy` → direct `d1`，慢速下载本机 640 KiB；`/ws/connections` 看到 `chain: [proxy, d1]`、`rule: ip_cidr=127.0.0.0/8`、下行速度约 180 KB/s，`/ws/traffic` 有下行速率，traffic_stats 写入 `container/127.0.0.1`、`node/d1`、`outbound/proxy` 各 655809 字节（640 KiB + 响应头）。
- 未做 / 已知限制：按容器归属已接入 `gateway.NameByIP`；内核 Running 只认面板自己拉起的进程；`/ws/connections` 每个客户端各自轮询内核；半点时区（如 UTC+5:30）下 6 小时 / 自然日分桶会偏半小时；DNS 查询日志和 sing-box 内核日志（M5 其余部分）未做；浏览器联调未跑。

**M4 进展（2026-12-09）：** DNS 后端 30 条路由从占位转为实现，core 内置 DNS 前端落地。还没有在 Linux / NAS 上用真实流量验收，所以 M4 保持未勾选。
- **数据流：** 查询依次经过以下环节：
  1. DNS 前端：`dns_listen`，默认 `0.0.0.0:1053`，UDP+TCP，设为 `off` 关闭。
  2. 本地记录：A/AAAA/CNAME/TXT，支持 `*.` 泛域名。
  3. customAllow。
  4. 拦截：customBlock 加上已启用的过滤列表，方式为 `nxdomain` 或 `zero_ip`。
  5. 缓存：按 TTL，统计命中。
  6. sing-box `dns-in`：`dns_inbound`，默认 `127.0.0.1:1054`，由生成器写进配置。

  内核未运行时回 SERVFAIL，日志记 `error`。监听失败会打印到终端和面板日志，`/dns/stats` 返回 503 `DNS_FRONT_UNAVAILABLE`，不会静默。
- **生效时机：**
  - 上游、规则、本地记录、`/dns/config` 走草稿，应用后生效。前端在 `config.applied` 后从已应用修订的 `source` 重新加载。
  - 过滤列表的增删改和刷新、清缓存，都立即生效。
- **source_ip_cidr：** 前端转发后，sing-box 看到的来源都是回环地址。为此：
  - 每条启用的来源规则多生成一个 `dns-in-src-<k>` 入站，端口为 dns_inbound + k。
  - 前端按原始客户端 IP 匹配后，转发到对应的入站。
  - 规则写成「来源 IP 或该入站」的 logical-or，所以经 tproxy 直达 sing-box 的查询仍按真实来源匹配。
- **生成器（sing-box 1.14 格式）：**
  - 上游地址拆成 `server` / `server_port` / `path`；域名上游自动带 `domain_resolver`，优先用 bootstrap 分组。
  - geosite 规则换成 `geosite-<名字>` 规则集；FakeIP 排除写成 `domain_regex`。
  - 写出 `cache_capacity`、`disable_cache`、`client_subnet`、`strategy`。
  - 本地 A/AAAA 记录写进 hosts 服务器，同名多条合并成数组；泛域名只由前端处理。
  - 经代理的 DNS 上游纳入 fetch-in 通道。
  - 真实 `sing-box check`（1.14.8）通过两种配置：完整配置（9 种上游、来源规则、geosite、FakeIP、ECS）和最小配置（无上游、关缓存）。
- **上游测试：**
  - 真实发一次 `example.com A` 查询，支持 UDP / TCP / DoT / DoH；经代理的上游走 fetch-in。
  - 查询失败时返回 200 加 `latency:null`。
  - DoQ / DHCP 返回 422 `DNS_TEST_UNSUPPORTED`；经代理但内核没运行时返回 409。
  - 延迟只存在内存里。
- **过滤列表：**
  - 用 netfetch 拉取，上限 32 MiB，超时 90 s。
  - 解析两种格式：adguard（`||x^`、`@@` 例外、`$important`，跳过正则 / 外观 / 路径规则）和 hosts。
  - 规范化后的内容存库（迁移 v6），不进快照。
  - HTML 等解析不出条目的内容按失败处理，不覆盖旧内容。
- **查询日志：**
  - 内存环形缓冲，2000 条。
  - `/ws/dns` 和 `/ws/logs` 一样做登录和 Origin 校验，会话失效时断开（1008）。
  - `client` 字段由 `ClientResolver` 给出，合并后注入 `gateway.NameByIP`（受管网络里的固定地址 → 容器名），解析不到为 null；容器详情页的「最近 DNS」按容器名从这里筛。
- **前端：** `/overview` 的 `features` 加了 `dns`，导航按 `/dns/` 放开；过滤列表页的提示改为「立即生效」。接口合同未变。
- **已知限制：**
  - `antiPollution` 只接受 `off`。sing-box 没有对应能力，其他值返回 400。
  - 过滤列表没有定时自动刷新。
  - `disableCache` 规则里的 geosite / rule_set 无法在前端展开，命中任一此类规则时保守地不缓存。
  - 日志里的上游只能显示「sing-box」或「sing-box（来源规则 k）」，看不到 sing-box 内部实际选中的服务器。
  - 统计在重启后清零。
  - PostgreSQL 路径只有单测覆盖，没有连真实 PG 跑过。
- 检查：`go vet ./...`、`go test ./... -count=1` 通过（Windows `t.TempDir` 清理 flake 重跑后通过）；前端 typecheck 通过，lint 0 错误 9 条警告（与基线相同）。
