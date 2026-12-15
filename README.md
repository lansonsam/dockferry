<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/banner-dark.svg">
    <img src="docs/assets/banner-light.svg" alt="DockFerry：把 Docker 容器摆渡到代理上" width="100%">
  </picture>
</p>

<p align="center">
  <a href="https://github.com/lansonsam/dockferry/actions/workflows/ci.yml"><img src="https://github.com/lansonsam/dockferry/actions/workflows/ci.yml/badge.svg?branch=main" alt="main 分支 CI"></a>
  &nbsp; Go 1.26 · Next.js 16 · sing-box · Linux amd64
</p>

# DockFerry

**让指定的 Docker 容器走代理，其余容器保持原有网络。** 在一个面板里配置出站策略和 DNS，查看每个容器的流量、连接与解析记录。适合运行 Docker 的 Linux NAS 或家庭服务器。

[一键安装](#一键安装) · [管理命令](#管理命令) · [核心能力](#核心能力) · [架构](#架构) · [升级与排障](#升级与排障) · [开发](#开发) · [文档](#文档)

## 一键安装

需要 **Linux x86_64、Docker Engine 28+、Compose v2+**、Bash、curl、常规 GNU 工具和支持 nftables / TPROXY 的内核。脚本使用本机 Docker socket。core 拥有宿主机网络管理权限，请先审阅 [install.sh](install.sh)，只在可信主机上运行。

**国内加速** · GHFast 下载脚本，Docker Hub 拉取镜像，可沿用 Docker 的 `registry-mirrors`。第三方镜像能修改脚本内容，使用前请核对可信源。

```sh
curl -fsSL --retry 3 https://ghfast.top/https://raw.githubusercontent.com/lansonsam/dockferry/main/install.sh | sudo bash -s -- install --registry dockerhub
```

**GitHub 直连** · 下载到可信目录并保留管理入口。先检查文件，再运行第二行。

```sh
curl -fsSL --retry 3 https://raw.githubusercontent.com/lansonsam/dockferry/main/install.sh -o install.sh
sudo bash install.sh install
```

输入 NAS 内网地址，例如 `192.168.1.10`，用浏览器打开 `http://192.168.1.10:3088`。在同一个浏览器完成向导，创建管理员、选择存储并按环境配置网关。初始化租约用于防止其他浏览器同时改写设置。

> **面板默认监听所有接口，HTTP 明文传输。** 请在启动前限制防火墙入站，只允许可信局域网或 Tailscale。需要远程访问时使用 HTTPS 反向代理，并把对应来源写入 `.env` 的 `DOCKFERRY_WEB_ORIGIN`。

## 管理命令

在保存脚本的目录运行。无参且输入输出均为终端时显示彩色菜单，设置 `NO_COLOR=1` 或使用管道可关闭颜色。

| 操作 | 命令 | 行为 |
| --- | --- | --- |
| 菜单 | `sudo bash install.sh` | 选择 1–5，0 退出 |
| 安装 | `sudo bash install.sh install --host 192.168.1.10 --port 3088` | 已安装时进入更新流程 |
| 更新 | `sudo bash install.sh update --version latest` | 别名 `upgrade`，先备份再拉取 |
| 诊断 | `sudo bash install.sh doctor` | 别名 `diagnose`，只读检查，出现 FAIL 返回 1 |
| 状态 | `sudo bash install.sh status` | 显示镜像、重启次数、健康状态和查看日志的命令 |
| 卸载 | `sudo bash install.sh uninstall` | 别名 `remove`，默认保留数据，交互时二次确认 |
| 参数 | `bash install.sh --help` | 查看环境变量和选项 |

- `--dir` / `DOCKFERRY_DIR` 默认 `/opt/dockferry`。自定义安装时每次管理都传同一目录。脚本管理标准双服务部署，数据绑定到 `data/`。
- `--host` / `DOCKFERRY_HOST` 接受逗号分隔的内网 IPv4，包括 Tailscale。修改 `--port` / `DOCKFERRY_PORT` 时同时传入地址，这会重建来源列表，另加的 HTTPS 来源需重新核对。
- `--registry` / `DOCKFERRY_REGISTRY` 支持 `auto`、`ghcr`、`dockerhub`。自动模式探测 GHCR，连接失败时切到 Docker Hub。两个镜像分别为 `lansonsam/dockferry-core`、`lansonsam/dockferry-web`。Docker Hub 的加速器对 GHCR 无效。
- `--version` / `DOCKFERRY_VERSION` 新装默认 `latest`，更新沿用已有标签。请在 [发布页](https://github.com/lansonsam/dockferry/releases) 核对目标版本。**main 上的脚本和源码可能领先于已发布镜像**，推送 main 只跑 CI，不会发布新镜像。
- `--yes` / `-y` 跳过询问。非交互卸载必须显式传 `--yes`。请先在面板解除容器代理、恢复业务 DNS。受管网络仍有接入时脚本会停止，绝不强制断开业务容器。仅在确认无需本地数据时加 `--purge`，配置、备份和外部数据库仍保留。

## 核心能力

| 场景 | 工作方式 |
| --- | --- |
| 容器拓扑与分流 | 在画布查看容器和网络关系，按容器切换网关或指定出站。普通接入无需重建 |
| 安全 DNS 注入 | 对符合条件的受管容器按原配置重建，核对网络、挂载、DNS 和运行状态，失败时尝试恢复。Compose、Swarm 等托管容器需在原编排文件声明 DNS |
| 策略组与测速 | 按名称排除高倍率节点和订阅提示，限制全量 `urltest` 候选。测速中心并发测量节点、策略组当前出站和 DNS 上游的延迟 |
| 独立 DNS 与自举 | 向导预设直连的国内、国外上游和 IP 自举，减少代理切换对解析的影响。支持来源分流、本地记录、FakeIP、过滤与缓存 |
| 配置与选路 | 草稿、规则预演、校验、快照和回滚。sing-box 缓存持久化 Clash 选择，面板显式切换后更新缓存标识 |
| 流量与日志 | 实时速率曲线、连接和历史流量。按来源、级别、关键词查日志，单独查看 HTTP 访问和 DNS 查询 |
| 管理与存储 | 初始化独占租约、登录会话、Origin 校验，支持 SQLite 和 PostgreSQL |

## 架构

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/architecture-dark.svg">
    <img src="docs/assets/architecture-light.svg" alt="DockFerry 架构图" width="100%">
  </picture>
</p>

浏览器访问 Next.js 面板。面板将 `/api/v1/*` 和 `/ws/*` 转发给监听 `127.0.0.1:18090` 的 Go core。**当前 sing-box 是 core 的子进程**，上图展示逻辑分工。

1. **接入**。Docker 将所选容器连接至 `dockferry-net`，通过网关优先级选择默认路由。已有长连接可能需要重连。
2. **分流**。来自 `df0` 的流量经 nftables / TPROXY 交给 sing-box。网关 DNS 前端默认监听 1053，处理本地记录、过滤和日志，再将查询转给内核。
3. **应用**。配置进入草稿，经 `sing-box check` 校验后加载。加载失败时尝试恢复上一版，保留草稿以便修正。

## 升级与排障

**更新会中断连接吗？** 脚本短暂停止运行中的 core，归档本地数据后恢复，再拉取镜像并由 Compose 按需重建。core 停止时分流规则可能阻断已接入容器的流量，请安排维护窗口。备份位于安装目录的 `backup-*`，含敏感配置，请限制访问。外部 PostgreSQL 必须单独备份。回退时先停服务并保留当前数据，再恢复同一时间点的配置、数据和旧镜像，避免用旧程序直接打开迁移后的库。

**旧库自动测速仍然太频繁？** 检查策略组的包含和排除表达式。仅当类型为 `urltest` 且包含表达式为 `.*` 时，自动匹配最多取前 24 个符合条件的启用节点。手选成员不占名额，其他表达式不截断。旧组可参考[向导排除规则](web/lib/group-candidates.ts)，按实际节点名称调整，预览候选后应用。

**如何读诊断结果？** `doctor` 检查宿主机、Docker、端口、磁盘、网络、DNS 和 HTTP。当前 core 的公开健康端点是 `/healthz`，只表示进程就绪。面板未提供 `/api/v1/health` 时参考面板 `/api/v1/version` 和 core 的联合结果。缺少 `dig` 或 `ss` 时会提示补装。

**Tailscale 与 BBR**。DockFerry 使用优先级 5100 和路由表 233。诊断只读核对 Tailscale 常见的 5210–5270 规则与表 52，不修改它们。TCP 使用 cubic 时，可结合内核支持和实测链路评估 BBR，脚本不修改 sysctl。

### 容器能上网，为什么没有 DNS 查询记录？

加入代理网络只改变路由，不会修改容器的 DNS 配置。Docker 自定义网络中的 `127.0.0.11` 是内置解析器，看到该地址无法判断外部查询是否经过网关。打开「容器列表 → 容器详情 → 最近 DNS」可查看 Docker 显式配置的上游。

在已接入代理网络且装有 `nslookup` 的容器内分别测试默认解析和指定网关解析。将第二条命令中的地址换成「代理网络」显示的网关，再到「DNS → 查询日志」清除筛选并继续接收记录。

```sh
nslookup example.org
nslookup example.com 172.30.0.1
```

- **只有第二条有记录且解析成功**时，默认解析可能经过了其他路径或命中了缓存。需要让外部查询交给网关时，可在目标 Compose 服务中设置 `dns: ["172.30.0.1"]`（按实际网关替换）。重建该服务会短暂中断运行，之后确认新容器已接入代理网络，再复测默认解析。只重启旧容器不会更新 Docker 的 DNS 配置。
- **两条都没有记录**时，检查日志页的实时连接和 DNS 监听提示，以及「代理网络」中的 DNS 重定向检查。若日志里有请求但状态为错误，请检查 sing-box 和上游解析。
- **全局有记录、容器详情为空**时，核对日志的来源 IP 和容器 IP。未匹配到容器名的记录只显示在全局日志。应用自身的缓存、DoH 或 DoT 也可能使普通 DNS 查询减少。

## 开发

建议使用 Go 1.26 和 Node.js 24。仓库根目录是 Go 后端，`web/` 是 Next.js 前端。本地开发只用于验证管理 API、配置生成和 UI；真实分流必须在 Linux Docker 环境验收。

```sh
# macOS / Linux
./dev.sh            # 后端 + 前端；./dev.sh core|web|mock 只起一部分

# Windows
dev.bat             # 同上；后端日志在 dockferry-core.log
```

启动配置在 `conf.yaml`（首次运行从 `conf.example.yaml` 复制，不进 git），优先级是环境变量 > `conf.yaml` > 默认值。`dev: true` 开启 API 调试台（`/api/v1/_debug`）和请求日志。数据库连接串只走 `DOCKFERRY_DB_DRIVER` / `DOCKFERRY_DB_DSN` 环境变量。

<details>
<summary><b>检查与构建</b></summary>

```sh
go vet ./...
go test ./... -count=1
go build -o ./dockferry-core .
npm --prefix web ci
npm --prefix web run typecheck           # 前端检查
npm --prefix web run lint
npm --prefix web run build
node --test web/scripts/gateway-regression.test.mjs
```

Windows 用 `build.bat` 编译，macOS/Linux 用 `build.sh`，产物在 `bin/`。

</details>

<details>
<summary><b>目录结构</b></summary>

```text
main.go                 入口：读配置 → app.New → 启动 / 优雅关闭
internal/
├── app/                唯一组装点，modules() 是模块接线图
├── api/<资源>/          一个资源一个包，模块之间互不 import
├── httpx/ session/ logbuf/ eventbus/ devtools/   共享包
├── store/              SQLite / PostgreSQL：草稿、修订、各资源表
└── platform/           singbox / docker / netfilter 适配
web/                    Next.js 前端（lib/api、schemas 是接口合同）
docs/                   设计文档
```

</details>

### 从源码部署（开发用）

在开发机上执行（需要 Go、Node 和到目标机的 ssh）：

```sh
# 目标机上先放一个 musl 版 sing-box（官方 release 的 linux-amd64-musl 包）
ssh myhost 'mkdir -p /opt/dockferry'
scp sing-box myhost:/opt/dockferry/sing-box
deploy/deploy.sh myhost          # 编译 core + 前端，传到目标机构建镜像并 docker compose up
```

目标机直连不了外网时，`deploy.sh` 会经 `ssh -R` 把本机代理（默认 `http://127.0.0.1:7890`，`PROXY=` 可改）借给镜像构建用。

## 文档

| 文档 | 内容 |
|---|---|
| [docs/backend-design.md](docs/backend-design.md) | 部署形态、服务边界、协作分工、验收要求 |
| [docs/backend-outline.md](docs/backend-outline.md) | 后端目录结构、模块解耦规则、全部路由现状 |
| [docs/backend-integration-plan.md](docs/backend-integration-plan.md) | 分阶段接入计划与验收记录 |
| [docs/data-model.md](docs/data-model.md) | SQLite/PostgreSQL 双方言表结构约定 |
| [docs/frontend-design.md](docs/frontend-design.md) | 前端功能范围与页面设计 |
| [AGENTS.md](AGENTS.md) | 仓库结构与代码审查规则 |

## License

见 [LICENSE](LICENSE)。图标来自 [Lucide](https://lucide.dev)（ISC），与前端使用的图标库一致。
