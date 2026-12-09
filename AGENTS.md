# AGENTS.md

DockFerry：开源 sing-box 网关面板（Docker 容器分流 + DNS）。Go 后端在仓库根目录，Next.js 前端在 `web/`。

**所有输出（审查意见、总结、说明）一律使用中文。** 代码、命令、标识符保持原样。

## 目录

- `main.go`：入口，只读环境变量、组装 `internal/app`、启动和优雅关闭。
- `internal/app`：唯一的组装点，`modules()` 是模块接线图。
- `internal/api/<资源>/`：一个资源一个包（setup、auth、nodes、dns/servers……）。
- `internal/httpx`、`session`、`logbuf`、`eventbus`、`buildinfo`：共享包。
- `internal/store`：持久化，支持 SQLite 和 PostgreSQL。
- `internal/platform/{singbox,docker,netfilter}`：系统适配。
- `web/lib/api/*.ts`、`web/schemas/*.ts`：前端实际使用的接口合同。
- 设计文档在 `docs/`：`backend-outline.md`（结构和解耦规则）、`backend-design.md`、`backend-review-guide.md`、`data-model.md`。

## 常用命令

```sh
go vet ./...
go test ./... -count=1
npm --prefix web run typecheck
npm --prefix web run lint
```

Windows 用 `build.bat` 编译，macOS/Linux 用 `build.sh`，产物在 `bin/`。

本地开发：macOS/Linux 用 `./dev.sh`，Windows 用 `dev.bat`，同时启动 Go 后端和 Next 前端（`core` / `web` / `mock` 只起一部分）。启动配置在 `conf.yaml`（模板 `conf.example.yaml`，不进 git），优先级：环境变量 > `conf.yaml` > 默认值；`dev: true` 开启 API 调试台和请求日志。

## Review guidelines

审查 PR 时重点检查下面这些。只报告真实的问题，并写清楚触发条件和影响；不要只转述 lint，不评论纯样式。

### 阻断级（必须指出）

- **安全边界：** 新路由默认要登录（`r.Handle`），公开路由必须显式用 `r.Public` 并说明理由；非 GET 请求要校验 Origin；密码、会话 Cookie、订阅地址、节点密钥、数据库连接串不能写进日志、错误信息或接口响应。
- **数据安全：** 打开数据库或读取凭据失败时，不能静默重置、重建或换库；初始化和配置应用不能出现“部分成功却报成功”。
- **宿主机：** 不能改动 Tailscale 的 `ip rule` 5210–5270 和路由表 52；只操作项目自己管理的容器和 `dockferry-net` 网络；调用系统命令用参数数组，不拼接 shell 字符串。
- **假成功：** 没实现的接口必须用 `r.Planned(...)` 返回 501，不能返回假数据或 `ok:true`。

### 重要级

- **模块解耦：** `internal/api/*` 之间不能互相 import；依赖在模块内定义窄接口，由 `internal/app` 注入；跨模块通知走 `eventbus`。
- **数据库：**
  - 迁移只追加新版本，不修改已发布的迁移。
  - SQL 写 `?` 占位符并经过 `db.Rebind()`，不拼接用户输入。
  - SQLite 和 PostgreSQL 都要能跑：方言差异只用 `{ID}`/`{BOOL}`/`{JSON}`/`{BLOB}` 占位符；时间存毫秒时间戳；列名避开保留字。
  - 改表结构要同步更新 `docs/data-model.md` 和 `internal/store` 的测试。
- **接口合同：** Go 返回的 JSON 要和 `web/schemas/*.ts` 一致；数组返回 `[]` 而不是 `null`；改合同时前端 schema、`web/mocks` 要一起改。
- **并发和资源：** 共享状态加锁；长连接在服务关闭、会话失效时要退出；打开的数据库、文件、连接要关闭。
- **测试：** 新行为要有测试；修 bug 要有能复现原问题的测试。

### 建议级

- 注释和文档用中文，说明“为什么”，不复述代码。
- 用户可见的错误信息用中文，并带稳定的错误码。
