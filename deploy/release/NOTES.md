DockFerry：开源 sing-box 网关面板，按 Docker 容器分流 + 分流 DNS + 监控。

## v1.1.2-beta.2 更新与修复（预发布）

- **策略组防风暴与选路优化**　新增策略组排除正则 `exclude_filter`（默认排除常见 `2x/3x/5x/10x` 高倍率、流量/到期/官网/星链及冷门标签），推荐间隔 `600s`、容差 `120ms`；对 `type=urltest` 且 `filter=".*"` 的全量自动组自动将候选上限收敛至 24 个（保留全部显式成员），避免大节点池并发测速打爆中转入口。开启 `experimental.cache_file` 自动保留 Clash 选路，并与面板显式选择代次联动，避免旧缓存覆盖新配置。
- **路由顺序与 DNS 抗波动**　修正编译后的 `route.rules` 顺序，在容器 `source_ip_cidr` 规则前优先保护私网/局域网直连及国内与用户分流规则；节点与 DNS 自身域名强制优先走直连 bootstrap 解析，避免自动选路抖动连带海外 DNS 雪崩，新增 5s 超时与 30s 乐观缓存。
- **容器拓扑与安全 DNS 注入重建**　新增容器网络三层拓扑画布（支持拖线接入、选中连线按 `Delete` 拔线）；提供一键安全 DNS 注入重建，校验不可变容器 ID / 网络 ID 接管身份、合并保留 `HostConfig.Mounts`（含匿名卷原卷名）与多网卡策略、重建前后核验网关 DNS 与容器内 `nslookup` 解析，独立恢复超时且不谎报回滚结果。
- **初始化向导与并发安全**　补全管理员创建与网关初始化两段式独占凭证流程，新增受限 `POST /api/v1/setup/subscription` 避免向导阶段 401，向导写操作与 `complete` 加并发提交门闸，`SetupReady` 拒绝降级与在途任务，配置应用终态与修订同事务提交。
- **测速、流量与日志中心**　新增全局并发测速页与跨页进度条，明确 `skipped` 状态不将停用节点计为超时；实时流量统一服务端毫秒时间戳、支持 60s/300s 完整回填并区分停滞与真实零流量；新增访问日志与 sing-box 日志管道。
- **全新管理脚本 `install.sh`**　升级终端彩色交互菜单与非交互子命令，完整支持 `install` / `update` / `uninstall` / `doctor` / `status`，升级前自动备份本地数据，卸载默认保留数据且不触碰 Tailscale `ip rule` 5210–5270 与路由表 52。

## 从 v1.1.1 / v1.1.2-beta.1 升级

1. 先备份数据目录（使用外部 PostgreSQL 时需单独备份数据库）。升级后自动执行 **v8 迁移**（新增策略组 `exclude_filter` / `selection_epoch` 与容器接管实例/网络 ID 字段）。
2. 旧库中已存在的容器接管记录缺少实例 ID 与网络 ID，如需使用一键 DNS 注入重建，请先在面板重新确认接管绑定，并先用独立测试容器验证卷与 `nslookup` 解析。
3. 旧库中已有的 `自动选择` 会保留原 `interval` / `tolerance` 与空 `exclude_filter`（重新应用时 `filter=".*"` 已自动生效 24 节点上限）；建议在「策略组」编辑页应用推荐排除规则与 `600s` / `120ms` 参数，并视本地可达性检查旧 Cloudflare DoH 出站后重新应用。
4. 确保 `DataDir/singbox` 已持久挂载且可写，供 `dockferry.db` 保存选路缓存。

## 安装（预发布版）

要求 Linux amd64、Docker 28+（带 compose 插件）、nftables 和内核模块 `nft_tproxy`。

下载本页附件 `install.sh` 后运行：

```bash
sudo bash install.sh install --version 1.1.2-beta.2
# 或从已有安装升级到本预发布版
sudo bash install.sh update --version 1.1.2-beta.2
```

国内网络可使用 [README 的一键安装命令](https://github.com/lansonsam/dockferry/blob/v1.1.2-beta.2/README.md#一键安装)（加上 `--version 1.1.2-beta.2 --registry dockerhub`）。

安装时输入这台机器的内网地址，之后在局域网浏览器打开 `http://<内网地址>:3088`，按向导创建管理员。

面板走明文 HTTP，只应在可信的局域网 / Tailscale 内访问，不要把 3088 端口暴露到公网（同网段的人能抓包看到密码和 Cookie）；公网访问请加 HTTPS 反向代理。

镜像（linux/amd64，core 内置 sing-box 1.14.8）：`ghcr.io/lansonsam/dockferry-core:1.1.2-beta.2`、`ghcr.io/lansonsam/dockferry-web:1.1.2-beta.2`，Docker Hub 同名 `lansonsam/dockferry-*:1.1.2-beta.2`（本预发布版不覆盖 `latest`）。

## 历史版本：v1.1.1 更新与修复

- **发布修复**　v1.1.0 的构建流水线因一项测试依赖宿主环境而中断，未产出镜像和安装包。该测试在有 Docker socket 的机器上（如 CI 运行环境）会误判容器分流可用。v1.1.1 修正测试使其与宿主环境无关，功能代码与 v1.1.0 一致。

## 功能

- **按容器分流**：一个开关把容器接入 `dockferry-net`（TPROXY + 策略路由），可指定出站；core 停止时 fail-closed，不会漏到直连。
- **代理管理**：节点（9 种协议）、订阅、策略组、路由规则、规则集；配置先进草稿，校验后应用，失败自动回滚，支持快照。
- **分流 DNS**：内置 DNS 前端，国内 / 国外上游、FakeIP、本地记录、广告过滤、查询日志与缓存。
- **监控**：网关概览、实时速率、连接、按容器流量、历史归档、sing-box 与后端日志。
- **运维**：备份恢复、API Token、访问控制；SQLite / PostgreSQL。

## 已知限制

- 只提供 amd64 镜像；只处理 IPv4 分流。
- 面板内升级 sing-box（`POST /core/upgrade`）未实现，升级 = 换镜像版本。
- 容器一键 DNS 注入重建仅保留挂载卷与配置，不会保留未挂卷的容器可写层改动，且需要镜像具备 `nslookup` 验证解析。
