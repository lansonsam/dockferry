import {
  Activity,
  Archive,
  BarChart3,
  Boxes,
  Cable,
  Cpu,
  Database,
  FileCode2,
  Filter,
  Gauge,
  Globe,
  Layers,
  ListOrdered,
  Network,
  NotebookText,
  Rss,
  ScrollText,
  Server,
  Settings,
  Shield,
  ShieldBan,
  Signpost,
  type LucideIcon,
} from "lucide-react";

export type NavItem = { title: string; href: string; icon: LucideIcon; keywords?: string };
export type NavGroup = { label: string | null; items: NavItem[] };

/** 侧边栏分组（设计文档 3.1） */
export const NAV: NavGroup[] = [
  { label: null, items: [{ title: "仪表盘", href: "/", icon: Gauge, keywords: "dashboard overview" }] },
  {
    label: "代理",
    items: [
      { title: "节点", href: "/proxies/nodes", icon: Server, keywords: "nodes proxy" },
      { title: "订阅", href: "/proxies/subscriptions", icon: Rss, keywords: "subscription" },
      { title: "策略组", href: "/proxies/groups", icon: Layers, keywords: "groups selector" },
      { title: "路由规则", href: "/proxies/rules", icon: Signpost, keywords: "rules route" },
      { title: "规则集", href: "/proxies/rulesets", icon: ListOrdered, keywords: "ruleset srs" },
    ],
  },
  {
    label: "容器",
    items: [
      { title: "容器列表", href: "/containers", icon: Boxes, keywords: "docker containers" },
      { title: "代理网络", href: "/containers/network", icon: Network, keywords: "dockferry-net nftables" },
    ],
  },
  {
    label: "DNS",
    items: [
      { title: "上游服务器", href: "/dns/servers", icon: Globe, keywords: "dns upstream doh" },
      { title: "分流规则", href: "/dns/rules", icon: Filter, keywords: "dns rules fakeip" },
      { title: "本地记录", href: "/dns/records", icon: NotebookText, keywords: "dns records hosts" },
      { title: "广告过滤", href: "/dns/filters", icon: ShieldBan, keywords: "adblock filters" },
      { title: "查询日志", href: "/dns/logs", icon: ScrollText, keywords: "dns logs query" },
      { title: "缓存", href: "/dns/cache", icon: Database, keywords: "dns cache" },
    ],
  },
  {
    label: "监控",
    items: [
      { title: "实时连接", href: "/monitor/connections", icon: Cable, keywords: "connections" },
      { title: "流量统计", href: "/monitor/traffic", icon: BarChart3, keywords: "traffic history" },
      { title: "日志", href: "/monitor/logs", icon: Activity, keywords: "logs" },
    ],
  },
  {
    label: "系统",
    items: [
      { title: "常规设置", href: "/settings/general", icon: Settings, keywords: "settings general" },
      { title: "配置文件", href: "/settings/config", icon: FileCode2, keywords: "config json" },
      { title: "备份与恢复", href: "/settings/backup", icon: Archive, keywords: "backup snapshot" },
      { title: "内核管理", href: "/settings/core", icon: Cpu, keywords: "core sing-box upgrade" },
      { title: "安全", href: "/settings/security", icon: Shield, keywords: "security password token" },
    ],
  },
];

const PANEL_PATHS = new Set(["/", "/monitor/logs", "/settings/security", "/settings/core"]);
export const isPanelPath = (href: string) => PANEL_PATHS.has(href);

/** 页面所属的后端功能模块（overview.features；与 internal/api/overview.Features 对应） */
const PATH_FEATURE: [prefix: string, feature: string][] = [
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
