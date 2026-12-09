# DockFerry

**把 Docker 容器“摆渡”到代理上。** DockFerry 是一个跑在 NAS / 家用服务器上的 sing-box 透明代理网关，配一个 Web 面板：
勾选一个容器，它的出站流量就走代理；取消勾选，立即恢复直连。不用改容器配置，也不用重建容器。

> 本仓库目前是前端（`dockferry-web`）。后端 `dockferry-core`（Go）正在设计中，前端自带完整的 mock 数据，可以独立运行和开发。

![仪表盘截图占位](docs/screenshots/dashboard.png)

## 功能

- **容器分流**：容器加入代理网络 `dockferry-net` 即走代理（`docker network connect --gw-priority`），可以给每个容器单独指定出站；支持按 label（`dockferry.proxy=true`）或名称自动加入。
- **首次运行向导**：设置管理员密码 → 环境检查（Docker、nftables、TPROXY、端口、Tailscale 共存）→ 一键创建代理网络 → 订阅 / DNS 预设 / 选择容器。
- **代理管理**：节点（9 种协议的动态表单、分享链接导入导出、二维码、批量测速）、订阅（流量 / 到期解析）、策略组（selector 一键切换）、路由规则（拖拽排序 + 命中测试器）、规则集。
- **内置 DNS**：国内 / 国外分流上游、FakeIP、本地记录、广告过滤、实时查询日志（客户端 IP 自动映射为容器名）、缓存管理。
- **监控**：实时连接（可断开）、历史流量（按容器 / 节点 / 出站）、日志。
- **安全的改动流程**：影响 sing-box 配置的修改先进入草稿，查看 JSON diff，`sing-box check` 通过后再应用；每次应用前自动快照，可随时回滚。
- 暗色 / 亮色主题，⌘K 命令面板，快捷键，手机可用。

## 截图

| 仪表盘 | 节点 | 容器 | 初始化向导 |
|---|---|---|---|
| _截图占位_ | _截图占位_ | _截图占位_ | _截图占位_ |

## 快速开始（前端 + mock）

需要 Node.js 20+ 和 npm。

```bash
git clone https://github.com/<you>/dockferry.git
cd dockferry/web
npm install
npm run dev
```

打开 <http://localhost:3000>。开发环境默认启用 mock（`.env.development` 里的 `NEXT_PUBLIC_USE_MOCK=1`），第一次打开会进入初始化向导，在向导里设置的密码就是之后的登录密码。

> mock 的初始化状态保存在 dev server 进程内存里，重启 dev server 后会重新进入向导；业务数据保存在浏览器内存里，整页刷新后恢复为示例数据。

## 连接真实后端

```bash
NEXT_PUBLIC_USE_MOCK=0 GATEWAY_CORE_URL=http://dockferry-core:8080 npm run build
npm start
```

设置 `GATEWAY_CORE_URL` 后，`/api/v1/*` 与 `/ws/*` 会反向代理到 dockferry-core，浏览器只访问同源地址。构建产物为 `output: "standalone"`，适合打包进 Docker 镜像。

## 开发

| 命令 | 说明 |
|---|---|
| `npm run dev` | 开发服务器（Turbopack） |
| `npm run build` | 生产构建 |
| `npm run lint` | ESLint |
| `npm run typecheck` | TypeScript 类型检查 |

技术栈：Next.js 16（App Router，`proxy.ts`）、React 19、TypeScript、Tailwind CSS v4、shadcn/ui、TanStack Query / Table / Virtual、Zustand、React Hook Form + Zod、Recharts、dnd-kit、Monaco Editor。

目录速览：

```
app/            路由（(dashboard) 面板页面、(auth) 登录与初始化向导、api/mock 仅 mock 模式的接口）
components/     ui（shadcn）、layout、common、各功能模块、setup、brand（Logo）
lib/api/        类型化 API 客户端（响应用 Zod 校验）
lib/ws/         WebSocket 频道 hook
mocks/          mock 后端：示例数据、路由、实时数据生成
schemas/        Zod schema（表单与 API 共用）
stores/         Zustand
```

设计文档见 [`docs/frontend-design.md`](../docs/frontend-design.md)。

## 贡献

欢迎提 Issue 和 PR。提交前请确认 `npm run lint`、`npm run typecheck`、`npm run build` 都能通过。

## 许可证

待定。
