import { AUTO_EXCLUDE } from "@/schemas/group";
import type { Node, NodeInput } from "@/schemas/node";
import type { Subscription } from "@/schemas/subscription";
import type { Group } from "@/schemas/group";
import type { Rule } from "@/schemas/rule";
import type { Ruleset } from "@/schemas/ruleset";
import type { AutoJoin, Container, Network } from "@/schemas/container";
import type { DnsConfig, DnsFilter, DnsRecord, DnsRule, DnsServer } from "@/schemas/dns";
import type { AccessControl, ApiToken, Session, Settings } from "@/schemas/system";
import { PROXY_NETWORK, PROXY_LABEL } from "@/lib/brand";
import { daysAgo, minutesAgo, pick, randInt, seeded, uuidLike } from "./random";

const r = seeded(20261123);

/* ------------------------------------------------------------------ */
/* 订阅                                                                 */
/* ------------------------------------------------------------------ */
export function seedSubscriptions(): Subscription[] {
  return [
    {
      id: "sub-a",
      name: "机场 A · 主力",
      url: "https://sub.example-a.net/api/v1/client/subscribe?token=8f3c1d",
      enabled: true,
      autoUpdateHours: 12,
      include: "",
      exclude: "过期|剩余|官网|到期",
      renameRules: "^\\[A\\]\\s*=>\n香港 IEPL=>香港",
      nodeCount: 0,
      lastUpdated: minutesAgo(95),
      usage: { upload: 18.4 * 1024 ** 3, download: 312.7 * 1024 ** 3, total: 1024 * 1024 ** 3, expire: daysAgo(-48) },
      history: [
        { at: minutesAgo(95), ok: true, nodeCount: 14, message: "更新成功，14 个节点" },
        { at: minutesAgo(95 + 720), ok: true, nodeCount: 14, message: "更新成功，14 个节点" },
        { at: minutesAgo(95 + 1440), ok: false, nodeCount: 0, message: "请求超时（通过 节点选择 出站，10s）" },
        { at: minutesAgo(95 + 2160), ok: true, nodeCount: 13, message: "更新成功，13 个节点" },
      ],
    },
    {
      id: "sub-b",
      name: "机场 B · 备用",
      url: "https://b-cloud.example.org/link/Qm9vazQ2?clash=1",
      enabled: true,
      autoUpdateHours: 24,
      include: "香港|日本|新加坡|美国",
      exclude: "",
      renameRules: "",
      nodeCount: 0,
      lastUpdated: daysAgo(0, 7),
      usage: { upload: 2.1 * 1024 ** 3, download: 46.3 * 1024 ** 3, total: 200 * 1024 ** 3, expire: daysAgo(-9) },
      history: [
        { at: daysAgo(0, 7), ok: true, nodeCount: 8, message: "更新成功，8 个节点" },
        { at: daysAgo(1, 7), ok: true, nodeCount: 8, message: "更新成功，8 个节点" },
      ],
    },
    {
      id: "sub-c",
      name: "自建 · 测试",
      url: "https://gist.githubusercontent.com/me/abc123/raw/nodes.txt",
      enabled: false,
      autoUpdateHours: 0,
      include: "",
      exclude: "",
      renameRules: "",
      nodeCount: 0,
      lastUpdated: daysAgo(12),
      usage: null,
      history: [{ at: daysAgo(12), ok: false, nodeCount: 0, message: "HTTP 404 Not Found" }],
    },
  ];
}

/* ------------------------------------------------------------------ */
/* 节点                                                                 */
/* ------------------------------------------------------------------ */
type Seed = [name: string, region: string, protocol: NodeInput["protocol"], sub: string | null];
const NODE_SEEDS: Seed[] = [
  ["香港 01 · IEPL", "HK", "vless", "sub-a"],
  ["香港 02 · IEPL", "HK", "vless", "sub-a"],
  ["香港 03 · HKT", "HK", "trojan", "sub-a"],
  ["香港 04 · Hy2", "HK", "hysteria2", "sub-a"],
  ["日本 01 · 东京", "JP", "vless", "sub-a"],
  ["日本 02 · 大阪", "JP", "vmess", "sub-a"],
  ["日本 03 · Hy2", "JP", "hysteria2", "sub-a"],
  ["新加坡 01", "SG", "trojan", "sub-a"],
  ["新加坡 02", "SG", "shadowsocks", "sub-a"],
  ["台湾 01 · HiNet", "TW", "vmess", "sub-a"],
  ["美国 01 · 洛杉矶", "US", "vless", "sub-a"],
  ["美国 02 · 圣何塞", "US", "tuic", "sub-a"],
  ["韩国 01 · 首尔", "KR", "shadowsocks", "sub-a"],
  ["德国 01 · 法兰克福", "DE", "trojan", "sub-a"],
  ["B-香港 HKBN", "HK", "shadowsocks", "sub-b"],
  ["B-香港 CMI", "HK", "shadowsocks", "sub-b"],
  ["B-日本 IIJ", "JP", "shadowsocks", "sub-b"],
  ["B-日本 NTT", "JP", "vmess", "sub-b"],
  ["B-新加坡 Akari", "SG", "trojan", "sub-b"],
  ["B-美国 Cogent", "US", "shadowsocks", "sub-b"],
  ["B-美国 GCP", "US", "vmess", "sub-b"],
  ["B-英国 伦敦", "GB", "trojan", "sub-b"],
  ["自建 · 东京 Reality", "JP", "vless", null],
  ["自建 · 洛杉矶 Hy2", "US", "hysteria2", null],
  ["自建 · WireGuard 家", "CN", "wireguard", null],
  ["公司 · SOCKS5", "CN", "socks", null],
  ["公司 · HTTP 代理", "CN", "http", null],
];

const HOSTS: Record<string, string[]> = {
  HK: ["hk1.edge-a.net", "hk2.edge-a.net", "hkt.edge-a.net", "hkbn.bcdn.io", "cmi.bcdn.io"],
  JP: ["tyo.edge-a.net", "osa.edge-a.net", "iij.bcdn.io", "ntt.bcdn.io", "jp.myvps.dev"],
  SG: ["sg1.edge-a.net", "sg2.edge-a.net", "akari.bcdn.io"],
  TW: ["hinet.edge-a.net"],
  US: ["lax.edge-a.net", "sjc.edge-a.net", "cogent.bcdn.io", "gcp.bcdn.io", "la.myvps.dev"],
  KR: ["sel.edge-a.net"],
  DE: ["fra.edge-a.net"],
  GB: ["lon.bcdn.io"],
  CN: ["home.ddns.example.com", "proxy.corp.example.com"],
};

const BASE_LATENCY: Record<string, number> = { HK: 45, JP: 85, SG: 110, TW: 70, US: 190, KR: 95, DE: 260, GB: 280, CN: 18 };

function makeNodeInput(name: string, region: string, protocol: NodeInput["protocol"]): NodeInput {
  const server = pick(HOSTS[region] ?? ["node.example.com"], r);
  const sni = server.replace(/^[^.]+\./, "www.");
  const c = { name, region, server };
  switch (protocol) {
    case "vless": {
      const reality = r() > 0.35;
      return {
        ...c, protocol, port: 443, uuid: uuidLike(r), flow: "xtls-rprx-vision", transport: "tcp", tls: true,
        sni: reality ? pick(["www.microsoft.com", "www.apple.com", "gateway.icloud.com", "addons.mozilla.org"], r) : sni,
        reality, publicKey: reality ? "jNXHt1yRo0vDuchQlIP6Z0ZvjT3KtzVI-T4E7RoLJS0" : "", shortId: reality ? "0123abcd" : "", fingerprint: "chrome",
      };
    }
    case "vmess":
      return { ...c, protocol, port: pick([443, 8443, 2083], r), uuid: uuidLike(r), alterId: 0, security: "auto", transport: "ws", path: "/ray", tls: true, sni };
    case "trojan":
      return { ...c, protocol, port: 443, password: "tr0jan-" + randInt(1000, 9999, r), sni, transport: "tcp", insecure: false };
    case "shadowsocks":
      return { ...c, protocol, port: randInt(20000, 40000, r), method: pick(["2022-blake3-aes-128-gcm", "aes-256-gcm", "chacha20-ietf-poly1305"] as const, r), password: "mock-ss-pass-" + randInt(10, 99, r), plugin: "" };
    case "hysteria2":
      return { ...c, protocol, port: pick([443, 8443, 30443], r), password: "hy2-" + randInt(1e5, 9e5, r), sni, upMbps: 50, downMbps: 300, obfsPassword: r() > 0.5 ? "salamander-key" : "", insecure: false };
    case "tuic":
      return { ...c, protocol, port: 443, uuid: uuidLike(r), password: "tuic-pass", congestion: "bbr", sni, alpn: "h3" };
    case "anytls":
      return { ...c, protocol, port: randInt(20000, 30000, r), password: "anytls-" + randInt(1e5, 9e5, r), sni, alpn: "h2", fingerprint: "chrome", insecure: false };
    case "wireguard":
      return { ...c, protocol, port: 51820, privateKey: "bW9jay1wcml2YXRlLWtleS1ub3QtcmVhbA==", peerPublicKey: "cGVlci1wdWJsaWMta2V5LWZvci1tb2NrLWRhdGE9", preSharedKey: "", localAddress: "10.8.0.3/32", mtu: 1408 };
    case "socks":
      return { ...c, protocol, port: 1080, username: "nas", password: "s0cks" };
    case "http":
      return { ...c, protocol, port: 3128, username: "", password: "", tls: false };
  }
}

export function seedNodes(): Node[] {
  return NODE_SEEDS.map(([name, region, protocol, sub], i) => {
    const base = BASE_LATENCY[region] ?? 150;
    const timeout = r() < 0.08;
    const untested = r() < 0.06;
    const latency = untested ? null : timeout ? -1 : Math.round(base * (0.7 + r() * 0.9));
    return {
      ...makeNodeInput(name, region, protocol),
      id: `node-${i + 1}`,
      enabled: !(sub === null && protocol === "http"),
      subscriptionId: sub,
      latency,
      testedAt: untested ? null : minutesAgo(randInt(1, 40, r)),
    } as Node;
  });
}

/* ------------------------------------------------------------------ */
/* 策略组                                                               */
/* ------------------------------------------------------------------ */
export function seedGroups(nodes: Node[]): Group[] {
  const names = (re: RegExp) => nodes.filter((n) => re.test(n.name)).map((n) => n.name);
  const base = { testUrl: "https://www.gstatic.com/generate_204", intervalSec: 600, toleranceMs: 120 };
  return [
    { id: "grp-select", tag: "节点选择", type: "selector", members: ["自动选择", "香港节点", "日本节点", "美国节点", ...names(/自建/)], filter: "", selected: "香港节点", ...base },
    { id: "grp-auto", tag: "自动选择", type: "urltest", members: [], filter: ".*", excludeFilter: AUTO_EXCLUDE, selected: "香港 02 · IEPL", ...base },
    { id: "grp-hk", tag: "香港节点", type: "urltest", members: [], filter: "香港|HK", selected: "香港 01 · IEPL", ...base },
    { id: "grp-jp", tag: "日本节点", type: "urltest", members: [], filter: "日本|东京|JP", selected: "日本 01 · 东京", ...base },
    { id: "grp-us", tag: "美国节点", type: "fallback", members: names(/美国/), filter: "", selected: "美国 01 · 洛杉矶", ...base },
    { id: "grp-media", tag: "流媒体", type: "selector", members: ["香港节点", "日本节点", "美国节点", "新加坡 01", "台湾 01 · HiNet"], filter: "", selected: "新加坡 01", ...base },
    { id: "grp-ai", tag: "AI 服务", type: "selector", members: ["美国节点", "日本节点", "自建 · 洛杉矶 Hy2", "自建 · 东京 Reality"], filter: "", selected: "自建 · 洛杉矶 Hy2", ...base },
    { id: "grp-dl", tag: "下载专用", type: "loadbalance", members: names(/^B-/), filter: "", selected: null, ...base, intervalSec: 600 },
  ];
}

/* ------------------------------------------------------------------ */
/* 路由规则                                                             */
/* ------------------------------------------------------------------ */
export function seedRules(): Rule[] {
  const rule = (id: string, partial: Partial<Rule> & Pick<Rule, "type" | "outbound">): Rule => ({
    id, values: [], logicalMode: "and", conditions: [], invert: false, note: "", enabled: true, hits: randInt(0, 50000, r), ...partial,
  });
  return [
    rule("rule-1", { type: "rule_set", values: ["geosite-private"], outbound: "direct", note: "局域网直连" }),
    rule("rule-2", { type: "ip_cidr", values: ["192.168.0.0/16", "10.0.0.0/8", "100.64.0.0/10", "172.16.0.0/12"], outbound: "direct", note: "内网与 Tailscale" }),
    rule("rule-3", { type: "rule_set", values: ["geosite-category-ads-all"], outbound: "block", note: "广告拦截" }),
    rule("rule-4", { type: "domain_suffix", values: ["openai.com", "chatgpt.com", "anthropic.com", "claude.ai", "gemini.google.com"], outbound: "AI 服务" }),
    rule("rule-5", { type: "domain_suffix", values: ["themoviedb.org", "tmdb.org", "thetvdb.com", "opensubtitles.org", "fanart.tv"], outbound: "流媒体", note: "Jellyfin / *arr 元数据刮削" }),
    rule("rule-6", { type: "rule_set", values: ["geosite-netflix"], outbound: "流媒体" }),
    rule("rule-7", { type: "source_ip_cidr", values: ["172.30.0.12/32"], outbound: "下载专用", note: "qbittorrent 全部走负载均衡" }),
    rule("rule-8", {
      type: "logical", logicalMode: "and", outbound: "节点选择", note: "Home Assistant 云服务",
      conditions: [
        { type: "source_ip_cidr", values: ["172.30.0.20/32"] },
        { type: "domain_suffix", values: ["nabucasa.com", "home-assistant.io"] },
      ],
    }),
    rule("rule-9", { type: "domain_suffix", values: ["docker.io", "ghcr.io", "quay.io", "docker.com"], outbound: "节点选择", note: "拉镜像" }),
    rule("rule-10", { type: "domain_keyword", values: ["github", "githubusercontent"], outbound: "节点选择" }),
    rule("rule-11", { type: "domain_regex", values: ["^.*\\.immich\\.app$"], outbound: "节点选择", enabled: false }),
    rule("rule-12", { type: "port", values: ["6881-6889", "51413"], outbound: "direct", note: "BT 端口直连" }),
    rule("rule-13", { type: "geosite", values: ["cn"], outbound: "direct" }),
    rule("rule-14", { type: "geoip", values: ["cn"], outbound: "direct" }),
    rule("rule-15", { type: "rule_set", values: ["geosite-geolocation-!cn"], outbound: "节点选择" }),
  ];
}

/* ------------------------------------------------------------------ */
/* 规则集                                                               */
/* ------------------------------------------------------------------ */
export function seedRulesets(): Ruleset[] {
  const S = "https://raw.githubusercontent.com/SagerNet/sing-geosite/rule-set";
  const mk = (id: string, tag: string, url: string, entries: number, h: number): Ruleset => ({
    id, tag, url, format: "binary", updateIntervalHours: 24, detour: "节点选择", entries, lastUpdated: minutesAgo(h * 60 + randInt(1, 59, r)), builtin: true, usedBy: 0,
  });
  return [
    mk("rs-1", "geosite-cn", `${S}/geosite-cn.srs`, 112_384, 3),
    mk("rs-2", "geoip-cn", "https://raw.githubusercontent.com/SagerNet/sing-geoip/rule-set/geoip-cn.srs", 8_912, 3),
    mk("rs-3", "geosite-geolocation-!cn", `${S}/geosite-geolocation-!cn.srs`, 46_021, 3),
    mk("rs-4", "geosite-category-ads-all", `${S}/geosite-category-ads-all.srs`, 132_540, 5),
    mk("rs-5", "geosite-netflix", `${S}/geosite-netflix.srs`, 214, 11),
    mk("rs-6", "geosite-private", `${S}/geosite-private.srs`, 58, 30),
  ];
}

/* ------------------------------------------------------------------ */
/* 容器                                                                 */
/* ------------------------------------------------------------------ */
type CSeed = {
  name: string; image: string; project: string | null; state?: Container["state"]; proxyIp?: string; outbound?: string;
  bridge?: string; ip: string; ports?: string[]; labels?: Record<string, string>; days?: number;
};
const CONTAINER_SEEDS: CSeed[] = [
  { name: "jellyfin", image: "jellyfin/jellyfin:10.10.3", project: "media", proxyIp: "172.30.0.11", ip: "172.18.0.2", ports: ["8096:8096/tcp"], labels: { [PROXY_LABEL]: "true" }, days: 6 },
  { name: "qbittorrent", image: "lscr.io/linuxserver/qbittorrent:5.0.2", project: "media", proxyIp: "172.30.0.12", outbound: "下载专用", ip: "172.18.0.3", ports: ["8080:8080/tcp", "6881:6881/tcp", "6881:6881/udp"], days: 6 },
  { name: "sonarr", image: "lscr.io/linuxserver/sonarr:4.0.11", project: "media", proxyIp: "172.30.0.13", ip: "172.18.0.4", ports: ["8989:8989/tcp"], labels: { [PROXY_LABEL]: "true" }, days: 6 },
  { name: "radarr", image: "lscr.io/linuxserver/radarr:5.15.1", project: "media", proxyIp: "172.30.0.14", ip: "172.18.0.5", ports: ["7878:7878/tcp"], labels: { [PROXY_LABEL]: "true" }, days: 6 },
  { name: "prowlarr", image: "lscr.io/linuxserver/prowlarr:1.27.0", project: "media", proxyIp: "172.30.0.15", outbound: "节点选择", ip: "172.18.0.6", ports: ["9696:9696/tcp"], days: 6 },
  { name: "bazarr", image: "lscr.io/linuxserver/bazarr:1.4.5", project: "media", ip: "172.18.0.7", ports: ["6767:6767/tcp"], days: 6 },
  { name: "homeassistant", image: "ghcr.io/home-assistant/home-assistant:2026.11", project: "home", proxyIp: "172.30.0.20", ip: "172.19.0.2", ports: ["8123:8123/tcp"], days: 2 },
  { name: "mosquitto", image: "eclipse-mosquitto:2.0.20", project: "home", ip: "172.19.0.3", ports: ["1883:1883/tcp"], days: 13 },
  { name: "zigbee2mqtt", image: "koenkk/zigbee2mqtt:1.42.0", project: "home", state: "restarting", ip: "172.19.0.4", ports: ["8081:8080/tcp"], days: 13 },
  { name: "immich-server", image: "ghcr.io/immich-app/immich-server:v1.122.0", project: "immich", ip: "172.20.0.2", ports: ["2283:2283/tcp"], days: 9 },
  { name: "immich-machine-learning", image: "ghcr.io/immich-app/immich-machine-learning:v1.122.0", project: "immich", proxyIp: "172.30.0.21", ip: "172.20.0.3", days: 9 },
  { name: "immich-postgres", image: "tensorchord/pgvecto-rs:pg14-v0.2.0", project: "immich", ip: "172.20.0.4", days: 9 },
  { name: "immich-redis", image: "redis:7.4-alpine", project: "immich", ip: "172.20.0.5", days: 9 },
  { name: "nextcloud", image: "nextcloud:30-apache", project: "cloud", ip: "172.21.0.2", ports: ["8443:443/tcp"], days: 21 },
  { name: "nextcloud-db", image: "mariadb:11.4", project: "cloud", ip: "172.21.0.3", days: 21 },
  { name: "vaultwarden", image: "vaultwarden/server:1.32.5", project: null, ip: "172.17.0.2", ports: ["8000:80/tcp"], days: 30 },
  { name: "watchtower", image: "containrrr/watchtower:1.7.1", project: null, proxyIp: "172.30.0.22", outbound: "节点选择", ip: "172.17.0.3", days: 30 },
  { name: "uptime-kuma", image: "louislam/uptime-kuma:1.23.15", project: null, state: "exited", ip: "", ports: ["3001:3001/tcp"], days: 40 },
  { name: "syncthing", image: "syncthing/syncthing:1.28", project: null, ip: "172.17.0.4", ports: ["8384:8384/tcp", "22000:22000/tcp"], days: 30 },
  { name: "dockferry-core", image: "ghcr.io/dockferry/dockferry-core:dev", project: "dockferry", ip: "host", days: 0 },
  { name: "dockferry-web", image: "ghcr.io/dockferry/dockferry-web:dev", project: "dockferry", ip: "172.22.0.2", ports: ["3000:3000/tcp"], days: 0 },
];

// 模拟 watchtower 已加入代理网络，仍沿用 Docker 默认 DNS，查询未到达网关。
export const dnsBypassContainer = "watchtower";

export function seedContainers(): Container[] {
  return CONTAINER_SEEDS.map((c, i) => {
    const state = c.state ?? "running";
    const bridgeName = c.project ? `${c.project}_default` : "bridge";
    const networks =
      c.ip === "host" ? [{ name: "host", ip: "192.168.50.31", proxy: false }] : c.ip ? [{ name: bridgeName, ip: c.ip, proxy: false }] : [];
    if (c.proxyIp && state === "running") networks.unshift({ name: PROXY_NETWORK, ip: c.proxyIp, proxy: true });
    const labels: Record<string, string> = { ...(c.labels ?? {}) };
    if (c.project) {
      labels["com.docker.compose.project"] = c.project;
      labels["com.docker.compose.service"] = c.name.replace(`${c.project}-`, "");
    }
    return {
      id: (0x3a7f9c00 + i * 0x1f3b7).toString(16) + "e1c2b4d5a6f7",
      name: c.name,
      image: c.image,
      state,
      status:
        state === "running" ? `Up ${c.days ? `${c.days} days` : "3 hours"}` : state === "exited" ? "Exited (1) 2 days ago" : "Restarting (1) 4 seconds ago",
      composeProject: c.project,
      networks,
      ports: c.ports ?? [],
      labels,
      createdAt: daysAgo((c.days ?? 0) + 1),
      proxied: !!c.proxyIp,
      outbound: c.outbound ?? "rule",
      upSpeed: 0,
      downSpeed: 0,
    };
  });
}

/** 客户端 IP → 容器名（用于 DNS 日志 / 连接表） */
export function containerIpMap(containers: Container[]): Map<string, string> {
  const m = new Map<string, string>();
  for (const c of containers) for (const n of c.networks) if (n.ip && n.name !== "host") m.set(n.ip, c.name);
  m.set("192.168.50.31", "NAS 宿主机");
  return m;
}

export function seedNetwork(): Network {
  return {
    name: PROXY_NETWORK,
    status: "ok",
    driver: "bridge",
    subnet: "172.30.0.0/24",
    gateway: "172.30.0.1",
    gwPriority: 100,
    ipv6: false,
    drift: [],
    nftables: [
      { name: "table inet dockferry", ok: true, detail: "已存在" },
      { name: "chain prerouting_tproxy", ok: true, detail: "ip saddr 172.30.0.0/24 → tproxy to :17893" },
      { name: "chain dns_hijack", ok: true, detail: "udp/tcp dport 53 → redirect :1053" },
      { name: "ip rule fwmark 0x1 lookup 100", ok: true, detail: "优先级 9000（已避开 Tailscale 5210–5270 / 表 52）" },
      { name: "ip route local default dev lo table 100", ok: true, detail: "已存在" },
    ],
    members: 0,
    checkedAt: new Date().toISOString(),
  };
}

export function seedAutoJoin(): AutoJoin {
  return { enabled: true, labelSelector: `${PROXY_LABEL}=true`, nameRegex: "^(sonarr|radarr|lidarr|readarr)$", defaultOutbound: "rule", restartOnJoin: false };
}

/* ------------------------------------------------------------------ */
/* DNS                                                                  */
/* ------------------------------------------------------------------ */
export function seedDnsServers(): DnsServer[] {
  return [
    { id: "dns-1", tag: "阿里 DoH", type: "doh", group: "domestic", address: "https://223.5.5.5/dns-query", detour: "direct", enabled: true, latency: 12 },
    { id: "dns-2", tag: "腾讯 DoH", type: "doh", group: "domestic", address: "https://doh.pub/dns-query", detour: "direct", enabled: true, latency: 18 },
    { id: "dns-3", tag: "114 UDP", type: "udp", group: "domestic", address: "114.114.114.114", detour: "direct", enabled: false, latency: 9 },
    { id: "dns-4", tag: "Cloudflare DoH", type: "doh", group: "foreign", address: "https://1.1.1.1/dns-query", detour: "direct", enabled: true, latency: 68 },
    { id: "dns-5", tag: "Google DoT", type: "dot", group: "foreign", address: "tls://8.8.8.8", detour: "节点选择", enabled: true, latency: 84 },
    { id: "dns-6", tag: "Quad9 DoQ", type: "doq", group: "foreign", address: "quic://dns.quad9.net", detour: "节点选择", enabled: false, latency: null },
    { id: "dns-7", tag: "Bootstrap 阿里", type: "udp", group: "bootstrap", address: "223.5.5.5", detour: "direct", enabled: true, latency: 6 },
    { id: "dns-8", tag: "DHCP 路由器", type: "dhcp", group: "bootstrap", address: "dhcp://auto", detour: "direct", enabled: true, latency: 2 },
  ];
}

export function seedDnsRules(): DnsRule[] {
  return [
    { id: "dr-1", matchType: "rule_set", values: ["geosite-private"], server: "DHCP 路由器", disableCache: false, enabled: true },
    { id: "dr-2", matchType: "geosite", values: ["cn", "apple-cn"], server: "阿里 DoH", disableCache: false, enabled: true },
    { id: "dr-3", matchType: "domain_suffix", values: ["docker.io", "ghcr.io", "github.com"], server: "Cloudflare DoH", disableCache: false, enabled: true },
    { id: "dr-4", matchType: "source_ip_cidr", values: ["172.30.0.12/32"], server: "Cloudflare DoH", disableCache: true, enabled: true },
    { id: "dr-5", matchType: "rule_set", values: ["geosite-geolocation-!cn"], server: "Cloudflare DoH", disableCache: false, enabled: true },
  ];
}

export function seedDnsRecords(): DnsRecord[] {
  return [
    { id: "rec-1", domain: "nas.lan", type: "A", value: "192.168.50.31", ttl: 600, enabled: true },
    { id: "rec-2", domain: "router.lan", type: "A", value: "192.168.50.1", ttl: 600, enabled: true },
    { id: "rec-3", domain: "*.home.lan", type: "A", value: "192.168.50.31", ttl: 300, enabled: true },
    { id: "rec-4", domain: "jellyfin.home.lan", type: "CNAME", value: "nas.lan", ttl: 300, enabled: true },
    { id: "rec-5", domain: "ha.home.lan", type: "A", value: "192.168.50.31", ttl: 300, enabled: true },
    { id: "rec-6", domain: "nas.lan", type: "AAAA", value: "fd00:50::31", ttl: 600, enabled: false },
    { id: "rec-7", domain: "_acme-challenge.home.lan", type: "TXT", value: "gfj9Xq...Rg85nM", ttl: 60, enabled: true },
  ];
}

export function seedDnsFilters(): DnsFilter[] {
  return [
    { id: "flt-1", name: "AdGuard DNS filter", url: "https://filters.adtidy.org/extension/chromium/filters/15.txt", format: "adguard", enabled: true, entries: 58_214, lastUpdated: minutesAgo(310) },
    { id: "flt-2", name: "EasyList China", url: "https://easylist-downloads.adblockplus.org/easylistchina.txt", format: "adguard", enabled: true, entries: 21_870, lastUpdated: minutesAgo(310) },
    { id: "flt-3", name: "anti-AD", url: "https://anti-ad.net/easylist.txt", format: "adguard", enabled: true, entries: 81_446, lastUpdated: minutesAgo(312) },
    { id: "flt-4", name: "StevenBlack hosts", url: "https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts", format: "hosts", enabled: false, entries: 132_102, lastUpdated: daysAgo(6) },
  ];
}

export function seedDnsConfig(): DnsConfig {
  return {
    strategy: "prefer_ipv4",
    finalServer: "Cloudflare DoH",
    fakeip: { enabled: true, inet4Range: "198.18.0.0/15", inet6Range: "fc00::/18", exclude: ["*.lan", "*.local", "time.*.com", "ntp.*.com", "+.stun.*.*", "+.msftconnecttest.com"] },
    antiPollution: "verify_cn_ip",
    ecs: { enabled: false, subnet: "114.86.0.0/24" },
    blockMode: "nxdomain",
    customBlock: ["analytics.tiktok.com", "*.doubleclick.net"],
    customAllow: ["s.youtube.com", "api.themoviedb.org"],
    cacheEnabled: true,
    cacheSize: 4096,
  };
}

/* ------------------------------------------------------------------ */
/* 系统                                                                 */
/* ------------------------------------------------------------------ */
export function seedSettings(): Settings {
  return {
    defaultMode: "rule",
    mode: "rule",
    mixedPort: 17890,
    tproxyPort: 17893,
    allowLan: true,
    logLevel: "info",
    sniff: true,
    sniffOverrideDestination: false,
    ipv6: false,
    delayTestUrl: "https://www.gstatic.com/generate_204",
    delayTimeoutMs: 5000,
    subscriptionDetour: "节点选择",
  };
}

export function seedSessions(): Session[] {
  return [
    { id: "sess-1", ip: "192.168.50.23", userAgent: "Chrome 142 · Windows 11", createdAt: daysAgo(0, 2), lastSeen: new Date().toISOString(), current: true },
    { id: "sess-2", ip: "100.101.12.7", userAgent: "Safari · iOS 26（Tailscale）", createdAt: daysAgo(2), lastSeen: minutesAgo(180), current: false },
    { id: "sess-3", ip: "192.168.50.41", userAgent: "Firefox 145 · macOS", createdAt: daysAgo(6), lastSeen: daysAgo(3), current: false },
  ];
}

export function seedTokens(): ApiToken[] {
  return [
    { id: "tok-1", name: "备份脚本", prefix: "gw_r_7Hc2", createdAt: daysAgo(20), lastUsed: daysAgo(0, 5), scope: "read" },
    { id: "tok-2", name: "Home Assistant 自动化", prefix: "gw_w_Q9x1", createdAt: daysAgo(8), lastUsed: minutesAgo(42), scope: "write" },
  ];
}

export function seedAccess(): AccessControl {
  return { enabled: true, cidrs: ["192.168.50.0/24", "100.64.0.0/10", "127.0.0.1/32"], loginRateLimit: 5 };
}
