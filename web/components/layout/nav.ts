import {
  Activity,
  BarChart3,
  Boxes,
  Cable,
  FileCode2,
  Gauge,
  Globe,
  Layers,
  NotebookText,
  Server,
  Settings,
  Signpost,
  type LucideIcon,
} from "lucide-react";

export type NavItem = { title: string; href: string; icon: LucideIcon; keywords?: string };
export type NavGroup = { label: string | null; items: NavItem[] };

/** 侧边栏分组（精简合并后的 12 项主导航，旧路由均保留重定向） */
export const NAV: NavGroup[] = [
  { label: null, items: [{ title: "仪表盘", href: "/", icon: Gauge, keywords: "dashboard overview" }] },
  {
    label: "代理",
    items: [
      { title: "节点与订阅", href: "/proxies/nodes", icon: Server, keywords: "nodes proxy subscription 订阅 speedtest delay latency 测速" },
      { title: "策略组", href: "/proxies/groups", icon: Layers, keywords: "groups selector urltest fallback" },
      { title: "路由规则", href: "/proxies/rules", icon: Signpost, keywords: "rules route ruleset srs 规则集" },
    ],
  },
  {
    label: "容器",
    items: [
      { title: "容器拓扑", href: "/containers", icon: Boxes, keywords: "docker containers network dockferry-net nftables 代理网络" },
    ],
  },
  {
    label: "DNS",
    items: [
      { title: "DNS 设置", href: "/dns/servers", icon: Globe, keywords: "dns upstream doh rules fakeip cache 上游 分流规则 缓存" },
      { title: "记录与过滤", href: "/dns/records", icon: NotebookText, keywords: "dns records hosts adblock filters 本地记录 广告过滤" },
    ],
  },
  {
    label: "监控",
    items: [
      { title: "实时连接", href: "/monitor/connections", icon: Cable, keywords: "connections active" },
      { title: "流量统计", href: "/monitor/traffic", icon: BarChart3, keywords: "traffic history stats" },
      { title: "日志中心", href: "/monitor/logs", icon: Activity, keywords: "logs access dns query 访问日志 查询日志" },
    ],
  },
  {
    label: "系统",
    items: [
      { title: "系统设置", href: "/settings/general", icon: Settings, keywords: "settings general security password token core sing-box upgrade 安全 内核" },
      { title: "配置与备份", href: "/settings/config", icon: FileCode2, keywords: "config json override backup snapshot 备份 快照" },
    ],
  },
];

const PANEL_PATHS = new Set(["/", "/monitor/logs", "/settings/general", "/settings/security", "/settings/core"]);
export const isPanelPath = (href: string) => PANEL_PATHS.has(href);

/** 页面所属的后端功能模块（overview.features；与 internal/api/overview.Features 对应） */
const PATH_FEATURE: [prefix: string, feature: string][] = [
  ["/speedtest", "proxies"],
  ["/proxies/", "proxies"],
  ["/settings/general", "settings"],
  ["/settings/config", "config"],
  // 容器分流：只有后端在 Linux 上连通 Docker 时才会报告 containers
  ["/containers", "containers"],
  ["/settings/backup", "backup"],
  ["/monitor/connections", "monitor"],
  ["/monitor/traffic", "monitor"],
  ["/dns/", "dns"],
];
export const featureOf = (href: string) => PATH_FEATURE.find(([p]) => href.startsWith(p))?.[1];

/** 网关全部就绪，或页面属于面板 / 已接入的功能模块 */
export const isPathAvailable = (href: string, gateway: boolean, features: ReadonlySet<string>) => {
  if (gateway || isPanelPath(href)) return true;
  const f = featureOf(href);
  return f !== undefined && features.has(f);
};
export const availableNav = (gateway: boolean, features: ReadonlySet<string> = new Set()) =>
  gateway
    ? NAV
    : NAV.map((group) => ({ ...group, items: group.items.filter((i) => isPathAvailable(i.href, false, features)) })).filter((group) => group.items.length);

export const ALL_NAV_ITEMS = NAV.flatMap((g) => g.items.map((i) => ({ ...i, group: g.label })));

export function findNav(pathname: string) {
  return ALL_NAV_ITEMS.find((i) => i.href === pathname) ?? ALL_NAV_ITEMS.filter((i) => i.href !== "/" && pathname.startsWith(i.href)).sort((a, b) => b.href.length - a.href.length)[0];
}
