<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/banner-dark.svg">
    <img src="docs/assets/banner-light.svg" alt="DockFerry：把 Docker 容器摆渡到代理上" width="100%">
  </picture>
</p>

<p align="center">
  Go 1.26 &nbsp;·&nbsp; Next.js 16 &nbsp;·&nbsp; sing-box &nbsp;·&nbsp; Docker 29.x &nbsp;·&nbsp; SQLite / PostgreSQL
</p>

<p align="center">
  <a href="#核心能力">核心能力</a> &nbsp;·&nbsp;
  <a href="#架构">架构</a> &nbsp;·&nbsp;
  <a href="#分流原理">分流原理</a> &nbsp;·&nbsp;
  <a href="#安全应用">安全应用</a> &nbsp;·&nbsp;
  <a href="#路线图">路线图</a> &nbsp;·&nbsp;
  <a href="#安装">安装</a> &nbsp;·&nbsp;
  <a href="#开发">开发</a> &nbsp;·&nbsp;
  <a href="#文档">文档</a>
</p>

DockFerry 是开源的 sing-box 网关面板：指定哪些 Docker 容器的流量走代理、哪些直连，附分流 DNS 与监控。

## 核心能力

下表列出项目的目标能力，各阶段的接入和验收进度见路线图。

| | 能力 | 说明 |
|---|---|---|
| <img src="docs/assets/icons/box.svg" width="20" height="20" alt=""> | **按容器分流** | 一个开关把容器接入 `dockferry-net`，出站流量交给 sing-box；关掉即恢复直连，不需要重建容器 |
| <img src="docs/assets/icons/server.svg" width="20" height="20" alt=""> | **代理管理** | 节点（9 种协议）、订阅、策略组、路由规则、规则集，支持拖拽排序和规则测试 |
| <img src="docs/assets/icons/globe.svg" width="20" height="20" alt=""> | **分流 DNS** | 国内 / 国外上游、FakeIP、本地记录、广告过滤、查询日志与缓存 |
| <img src="docs/assets/icons/history.svg" width="20" height="20" alt=""> | **草稿与回滚** | 改动先进入草稿，校验通过后加载到内核。加载失败时尝试恢复旧配置，应用任务记录结果 |
| <img src="docs/assets/icons/activity.svg" width="20" height="20" alt=""> | **实时监控** | 速率曲线、实时连接、历史流量、sing-box 与后端日志 |
| <img src="docs/assets/icons/shield.svg" width="20" height="20" alt=""> | **默认安全** | 路由默认要登录，写请求校验 Origin，密码和节点密钥不进日志与响应，不碰 Tailscale 路由 |

## 架构

生产部署面向 Linux NAS 上的 Docker 28+（实测 29.10）。下图为目标架构；第一版落地时 sing-box 作为 core 的子进程运行（见下方说明和「部署」一节）。

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/architecture-dark.svg">
    <img src="docs/assets/architecture-light.svg" alt="DockFerry 架构图" width="100%">
  </picture>
</p>

- **sing-box 当前作为 core 的子进程运行**（core 容器 host 网络 + `NET_ADMIN`）。应用配置时先 `sing-box check`，再重启内核，加载失败自动回滚到上一版本；core 启动时用活跃配置自动拉起内核。设计文档里的“独立 singbox 容器”留作后续形态。
- **nftables / TPROXY 在 core 容器里执行**（`cap_add: NET_ADMIN`），不另设特权 sidecar。
- 浏览器只访问 `/api/v1/*` 和 `/ws/*`，接触不到 Docker socket、sing-box 控制端口或管理凭据。

详细架构和关键决策见 [docs/backend-design.md](docs/backend-design.md) §3。

## 分流原理

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/routing-dark.svg">
    <img src="docs/assets/routing-light.svg" alt="容器流量与 DNS 分流流程" width="100%">
  </picture>
</p>

1. “走代理”开关执行 `docker network connect --gw-priority 100 dockferry-net <容器>`，默认路由改走 `dockferry-net`，原有网络和端口映射保留。
2. 宿主机 nftables 把这个子网的出站流量 TPROXY 到 sing-box，由路由规则决定走节点、直连还是拦截。
3. 53 端口劫持到内置 DNS，按规则选择上游，可启用 FakeIP 和广告过滤。
4. 关闭开关即 `disconnect`，恢复直连。已建立的长连接不会自动切换，面板会提示重启容器。
5. core 停止时代理容器断网（nftables 兜底丢弃），不会悄悄改走直连。策略路由用优先级 5100 / 表 233，不碰 Tailscale 的 5210–5270 / 表 52。

## 安全应用

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/safe-apply-dark.svg">
    <img src="docs/assets/safe-apply-light.svg" alt="草稿、校验、快照与回滚流程" width="100%">
  </picture>
</p>

所有配置改动（节点、订阅、策略组、规则、规则集、DNS、容器指定出站）先进草稿，可预览差异。应用时先生成并 `sing-box check` 候选配置，再加载到内核，最后写入配置修订和快照。校验失败保留草稿；内核加载失败自动回滚到上一版本并保留草稿；快照可对比、可一键恢复。这些已在真实内核上验收。

## 路线图

| 阶段 | 内容 | 已实现路由 | 状态 |
|---|---|---|---|
| **M1** 面板 | 初始化向导、登录与会话、概览、日志 WebSocket | 13 / 13 | 已验收 |
| **M2** 配置 | 草稿、节点与分享链接、订阅、策略组、规则、规则集、配置应用、快照与回滚 | 53 / 54 | 已验收（`/core/upgrade` 未做） |
| **M3** 容器 | Docker 环境检查、代理网络、容器开关、指定出站、自动加入 | 11 / 11 | NAS 实机验收 |
| **M4** DNS | 上游、分流、FakeIP、本地记录、过滤、查询日志、缓存 | 30 / 30 | NAS 实机验收 |
| **M5** 监控 | 实时流量、连接、事件、历史归档 | 6 / 6 | NAS 实机验收 |
| **M6** 运维 | 备份、API Token、访问控制、部署 | 7 / 7 | 已实现 |

共注册 121 条路由，其中 120 条已接入处理器，只有 `POST /core/upgrade` 返回 `501 NOT_IMPLEMENTED`（部署形态下升级内核 = 换镜像）。各阶段的验收记录见 [前后端接入计划](docs/backend-integration-plan.md)。

## 技术栈

| 层 | 选型 |
|---|---|
| 后端 | Go 1.26 · `net/http` · gorilla/websocket · SQLite（modernc，纯 Go）/ PostgreSQL（pgx） |
| 前端 | Next.js 16 · React 19 · TypeScript · Tailwind v4 · shadcn/ui · TanStack Query / Table · Zustand · Zod |
| 内核 | sing-box（core 子进程，musl 版）· Clash API · nftables TPROXY |

## 开发

仓库根目录是 Go 后端，`web/` 是 Next.js 前端。本地开发只用于验证管理 API、配置生成和 UI；真实分流必须在 Linux Docker 环境验收。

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
go vet ./... && go test ./... -count=1   # 后端检查
npm --prefix web run typecheck           # 前端检查
npm --prefix web run lint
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

## 安装

要求：Linux amd64、Docker 28+（带 compose 插件）、nftables 和内核 TPROXY 模块（`nft_tproxy`）。

```sh
curl -fsSL https://raw.githubusercontent.com/lansonsam/dockferry/main/install.sh | sudo bash
# 国内网络（raw.githubusercontent.com 直连不通时）：
curl -fsSL https://ghfast.top/https://raw.githubusercontent.com/lansonsam/dockferry/main/install.sh | sudo bash
# 安装时输入这台机器的内网地址（如 192.168.1.10），之后在局域网浏览器打开 http://192.168.1.10:3088，按向导创建管理员
```

- 镜像同时发布在 GHCR（`ghcr.io/lansonsam/dockferry-core` / `-web`）和 Docker Hub（`lansonsam/dockferry-core` / `-web`），sing-box 1.14.8 已内置在 core 镜像里。脚本连不上 GitHub 时自动改用 Docker Hub，国内建议在 `/etc/docker/daemon.json` 配置 `registry-mirrors`（它只加速 Docker Hub，对 ghcr.io 无效）；也可用 `DOCKFERRY_REGISTRY=ghcr|dockerhub` 指定。
- 安装到 `/opt/dockferry`（`DOCKFERRY_DIR=` 可改），数据在 `/opt/dockferry/data`；版本写在 `.env` 的 `DOCKFERRY_VERSION`，指定版本用 `sudo DOCKFERRY_VERSION=1.0.0 bash`。
- 升级：重新运行安装脚本。卸载：`... | sudo bash -s -- uninstall`（保留数据，加 `--purge` 一起删除；会清理本项目的 nftables 表 `inet dockferry` 和策略路由）。
- 面板（web）监听 `0.0.0.0:3088`，core API 只监听 `127.0.0.1:18090`。允许的访问地址写在 `.env` 的 `DOCKFERRY_WEB_ORIGIN`（逗号分隔，http 只允许 localhost 和内网 IP），换地址：`sudo DOCKFERRY_HOST=<新地址> bash install.sh`；不跑脚本时可用 `DOCKFERRY_HOST=` 预先指定，多个地址（例如再加 Tailscale IP）用逗号分隔。
- **风险：** 面板走明文 HTTP，同一局域网里的人能抓包看到登录密码和会话 Cookie。只在可信的家庭网络 / Tailscale 内使用，不要把 3088 端口暴露到公网；需要公网访问请在前面放 HTTPS 反向代理，并把 `https://` 地址加进 `DOCKFERRY_WEB_ORIGIN`。
- 内置 DNS 前端监听 `0.0.0.0:1053`；受管网络里容器的 53 端口流量会被劫持到这里。Docker 默认的内置 DNS（127.0.0.11）不经过受管网络，需要 DNS 日志 / 过滤的容器请设 `dns: 172.30.0.1`。
- core 停止时不撤销分流规则（fail-closed）：接入 `dockferry-net` 的容器在 core 停止期间无法联网，而不是绕过代理直连。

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
