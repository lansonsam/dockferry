DockFerry：开源 sing-box 网关面板，按 Docker 容器分流 + 分流 DNS + 监控。

## 本版变化（v1.0.1）

- 国内安装加速：镜像同时发布到 Docker Hub（`lansonsam/dockferry-core` / `-web`），安装脚本连不上 GitHub 时自动改用，可配合 Docker 的 `registry-mirrors` 加速；`DOCKFERRY_REGISTRY=ghcr|dockerhub` 可手动指定。
- 安装脚本内置 compose.yaml，安装时只需要下载脚本本身。

## 安装

要求 Linux amd64、Docker 28+（带 compose 插件）、nftables 和内核模块 `nft_tproxy`。

```sh
curl -fsSL https://raw.githubusercontent.com/lansonsam/dockferry/main/install.sh | sudo bash
# 国内网络：
curl -fsSL https://ghfast.top/https://raw.githubusercontent.com/lansonsam/dockferry/main/install.sh | sudo bash
```

安装时输入这台机器的内网地址，之后在局域网浏览器打开 `http://<内网地址>:3088`，按向导创建管理员。

面板走明文 HTTP，只应在可信的局域网 / Tailscale 内访问，不要把 3088 端口暴露到公网（同网段的人能抓包看到密码和 Cookie）；公网访问请加 HTTPS 反向代理。

镜像（linux/amd64，core 内置 sing-box 1.14.8）：`ghcr.io/lansonsam/dockferry-core`、`ghcr.io/lansonsam/dockferry-web`，Docker Hub 同名 `lansonsam/dockferry-*`。

## 功能

- **按容器分流**：一个开关把容器接入 `dockferry-net`（TPROXY + 策略路由），可指定出站；core 停止时 fail-closed，不会漏到直连。
- **代理管理**：节点（9 种协议）、订阅、策略组、路由规则、规则集；配置先进草稿，校验后应用，失败自动回滚，支持快照。
- **分流 DNS**：内置 DNS 前端，国内 / 国外上游、FakeIP、本地记录、广告过滤、查询日志与缓存。
- **监控**：网关概览、实时速率、连接、按容器流量、历史归档、sing-box 与后端日志。
- **运维**：备份恢复、API Token、访问控制；SQLite / PostgreSQL。

## 已知限制

- 只提供 amd64 镜像；只处理 IPv4 分流。
- 面板内升级 sing-box（`POST /core/upgrade`）未实现，升级 = 换镜像版本。
- Docker 内置 DNS（127.0.0.11）不经过受管网络，需要 DNS 日志 / 过滤的容器请设 `dns: 172.30.0.1`。
