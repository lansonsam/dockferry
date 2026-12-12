# DockFerry 数据模型

表结构定义在 `internal/store/schema.go`，迁移在 `internal/store/migrate.go`。SQLite 和 PostgreSQL 用**同一份 SQL 和同一套读写代码**，`internal/store/schema_test.go` 的 `verifySchema` 对两种数据库跑相同的检查。

## 约定

| 项 | 规则 |
|---|---|
| 方言差异 | 只用占位符：`{ID}` 自增主键、`{BOOL}`、`{JSON}`（PG 为 JSONB）、`{BLOB}`（PG 为 BYTEA） |
| 时间 | `BIGINT` 毫秒 Unix 时间戳（UTC），取值用 `store.NowMillis()`；可空表示“从未” |
| 主键 | 业务资源用应用生成的 TEXT（`store.NewID()`，16 位十六进制）；日志、统计类用 `{ID}` |
| 顺序 | 有顺序的资源单独存 `position`，不靠主键或插入顺序 |
| 占位符 | SQL 里写 `?`，执行前 `db.Rebind()`（PG 换成 `$1…`） |
| 列名 | 避开保留字：`match_values`（不用 values）、`server_group`（不用 group）、`include_filter/exclude_filter` |
| 迁移 | 只追加新版本，不改已发布的迁移；每个版本一个事务；PG 用咨询锁防并发迁移；库比程序新时拒绝启动 |

## 初始化时的检查

- **SQLite：**
  - 打开时先设置 `busy_timeout`，事务用 `BEGIN IMMEDIATE`（`_txlock=immediate`）；多个进程同时打开同一个库时，迁移只执行一次。连接阶段遇到 `SQLITE_BUSY` 最多重试 5 秒。
  - 必须能启用外键和 WAL（网络盘上 WAL 失败会直接报错），`synchronous=NORMAL`。
  - 路径：留空为 `<数据目录>/dockferry.db`；相对路径**相对于数据目录**，不是启动时的工作目录；初始化时保存为绝对路径，早期保存的相对路径在启动时改写。
  - 权限：新库先以 0600 创建；Linux/macOS 上主文件和 `-wal`、`-shm` 都必须是 0600，设置失败或仍对其他用户开放时拒绝启动。Windows 由数据目录的 ACL 决定，不检查。
  - 非初始化启动时文件不存在直接报错，不会重建空库。
- **PostgreSQL：**最低 12；默认 `application_name=dockferry`、连接超时 10 秒（连接串里写了就用连接串的）；迁移在咨询锁内执行并在锁内复查版本。
- 迁移后在**一个事务里**按固定顺序写入 `meta`：`install_id`、`created_at`、`created_version`；已存在的键不覆盖，只补缺的。

## 初始化中断

初始化顺序是：数据库连接并迁移 → 保存 `database.json` → 写 `admin.json`。`admin.json` 是“初始化完成”的唯一标志。

启动时如果没有 `admin.json` 却有 `database.json`，说明上次在最后一步之前中断了：自动删除 `database.json`（撤销数据库选择），在日志里说明，让向导重新选择。已经建好的表保留，下次迁移可重复执行。

## 健康状态

`GET /api/v1/core` 的 `backend.database` 里：`ready` 只表示已初始化并持有连接；`healthy` 表示这次请求实际查询成功。断线或超时时 `healthy=false`、`error` 给出脱敏原因，`schemaVersion` 为 0。

## 表

| 表 | 对应接口 / 前端 schema | 说明 |
|---|---|---|
| `meta` | — | 安装级元数据 |
| `settings` | settings、dns/settings、access、auto-join、override | 每个 key 一行 JSON：`general` / `dns` / `access` / `autojoin` / `override`。`access` 是运维设置，保存即生效、不进草稿，也不随备份导出或导入 |
| `subscriptions`、`subscription_history` | subscription.ts | 删除订阅级联删除历史和节点 |
| `nodes` | node.ts | 节点名唯一（迁移 v3）。公共字段单列，协议字段（含密钥）在 `options`，CRUD 响应和脱敏导出均隐藏凭据 |
| `proxy_groups` | group.ts | `tag` 唯一；`members` 为 JSON 数组 |
| `rules` | rule.ts | 命中数是运行时统计，不入库 |
| `rulesets` | ruleset.ts | `tag` 唯一。迁移 v4 增加缓存 `content` 和并发校验版本 `refresh_version`，并清除没有对应内容的旧刷新记录。迁移 v7 起 binary 规则集缓存的是反编译后的源 JSON（不再是原始 .srs 二进制），旧二进制缓存被清空：缓存的唯一消费者是 `/rules/test` 的本地预演（sing-box 运行时自行下载远程二进制，不读面板缓存） |
| `dns_servers`、`dns_rules`、`dns_records` | dns.ts | 资源表即草稿；上游测速延迟放内存，不入库；查询日志、统计放内存，重启清零 |
| `dns_filters` | dns.ts | 运行时数据：不进草稿、不进快照（`config_revisions.source` 不含它，快照恢复不回滚过滤列表）。迁移 v6 增加规范化后的列表内容 `content`（每行 `S`/`E`/`AS`/`AE` + 域名：后缀 / 精确 / 例外后缀 / 例外精确）和并发校验版本 `refresh_version`，并清除没有对应内容的旧刷新记录；改 url / format 时清空内容 |
| `container_policies` | container.ts | 按容器名记分流设置；容器列表实时读 Docker。迁移 v5 增加 `ip`：容器在 dockferry-net 里的固定地址（按来源 IP 生成路由规则，compose 重建后按名字接回同一地址） |
| `draft_state`、`draft_changes` | config/pending | 资源表即草稿；`draft_state` 单行，`revision` 做并发冲突检测 |
| `config_revisions` | snapshots、config/current | 每次成功应用一条（即快照）；`source` 存资源导出，`config` 存通过 check 的原文 |
| `apply_jobs` | config/apply | 状态 pending→checking→swapping→reloading→succeeded/failed/degraded；重启后核对未结束任务 |
| `api_tokens` | tokens | 只存前缀（`dft_` + 12 位十六进制，唯一）和整串令牌的 SHA-256；`last_used` 节流为每分钟最多写一次 |
| `traffic_stats` | traffic | 按小时汇总（bucket 为整点毫秒），维度 container / node / outbound；采集器 UPSERT 累加，保留 13 个月 |

## 测试 PostgreSQL

```powershell
$env:DOCKFERRY_TEST_PG_DSN = "postgres://user:<密码>@host:5432/db?sslmode=disable"
go test ./internal/store -run TestPostgres -v -count=1
```

测试在临时 schema `dockferry_test_<随机>` 里建表，结束后删除，不影响库里原有的表。
