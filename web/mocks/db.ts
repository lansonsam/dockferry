import { matchedNodes } from "@/schemas/group";
import type { Node } from "@/schemas/node";
import type { Subscription } from "@/schemas/subscription";
import type { Group } from "@/schemas/group";
import type { Rule } from "@/schemas/rule";
import type { Ruleset } from "@/schemas/ruleset";
import type { AutoJoin, Container, Network } from "@/schemas/container";
import type { DnsConfig, DnsFilter, DnsRecord, DnsRule, DnsServer } from "@/schemas/dns";
import type { AccessControl, ApiToken, SingBox, Override, PendingChange, Session, Settings, Snapshot } from "@/schemas/system";
import * as seed from "./seed";
import { daysAgo, minutesAgo, uid } from "./random";

/** 影响 sing-box 配置的状态：改动先进入草稿（draft），应用后同步到 applied */
export type ConfigState = {
  nodes: Node[];
  subscriptions: Subscription[];
  groups: Group[];
  rules: Rule[];
  rulesets: Ruleset[];
  dnsServers: DnsServer[];
  dnsRules: DnsRule[];
  dnsRecords: DnsRecord[];
  dnsFilters: DnsFilter[];
  dnsConfig: DnsConfig;
  settings: Settings;
  override: Override;
};

export type Db = {
  draft: ConfigState;
  applied: ConfigState;
  changes: PendingChange[];
  containers: Container[];
  network: Network;
  autoJoin: AutoJoin;
  snapshots: { meta: Snapshot; state: ConfigState }[];
  sessions: Session[];
  tokens: ApiToken[];
  access: AccessControl;
  core: SingBox;
  coreStartedAt: number;
  password: string;
  dnsCacheCleared: number;
  /** 初始化向导环境检查的执行次数（第一次故意给出失败项） */
  setupCheckRuns: number;
};

const clone = <T>(v: T): T => structuredClone(v);

function createDb(): Db {
  const nodes = seed.seedNodes();
  const subscriptions = seed.seedSubscriptions().map((s) => ({
    ...s,
    nodeCount: nodes.filter((n) => n.subscriptionId === s.id).length,
  }));
  const state: ConfigState = {
    nodes,
    subscriptions,
    groups: seed.seedGroups(nodes),
    rules: seed.seedRules(),
    rulesets: seed.seedRulesets(),
    dnsServers: seed.seedDnsServers(),
    dnsRules: seed.seedDnsRules(),
    dnsRecords: seed.seedDnsRecords(),
    dnsFilters: seed.seedDnsFilters(),
    dnsConfig: seed.seedDnsConfig(),
    settings: seed.seedSettings(),
    override: {
      enabled: false,
      json: JSON.stringify({ experimental: { cache_file: { enabled: true, store_fakeip: true } } }, null, 2),
    },
  };
  const reasons = ["应用 3 项改动（路由规则）", "应用 1 项改动（DNS 上游）", "订阅自动更新", "应用 5 项改动", "手动快照：升级内核前", "应用 2 项改动（策略组）"];
  const snapshots = reasons.map((reason, i) => ({
    meta: {
      id: `snap-${6 - i}`,
      createdAt: i === 0 ? minutesAgo(48) : daysAgo(i, i * 3),
      reason,
      sizeBytes: 18_000 + i * 731,
      changes: Number(reason.match(/(\d+) 项/)?.[1] ?? 0),
      auto: !reason.startsWith("手动"),
    },
    state: clone(state),
  }));
  const containers = seed.seedContainers();
  const network = seed.seedNetwork();
  network.members = containers.filter((c) => c.proxied).length;
  return {
    draft: clone(state),
    applied: clone(state),
    changes: [],
    containers,
    network,
    autoJoin: seed.seedAutoJoin(),
    snapshots,
    sessions: seed.seedSessions(),
    tokens: seed.seedTokens(),
    access: seed.seedAccess(),
    core: {
      running: true,
      version: "1.12.4",
      latestVersion: "1.12.6",
      channel: "stable",
      uptimeSec: 0,
      pid: 2871,
      memoryBytes: 86 * 1024 * 1024,
      goroutines: 214,
      geo: [
        { name: "geoip.db", version: "202611200", updatedAt: daysAgo(3), sizeBytes: 5_820_000 },
        { name: "geosite.db", version: "202611210", updatedAt: daysAgo(2), sizeBytes: 9_140_000 },
      ],
      history: [
        { at: daysAgo(3, 4), event: "内核启动（1.12.4）" },
        { at: daysAgo(8), event: "升级 1.12.2 → 1.12.4" },
        { at: daysAgo(15), event: "内核崩溃后自动重启（exit status 2）" },
      ],
    },
    coreStartedAt: Date.now() - (3 * 86400 + 4 * 3600 + 17 * 60) * 1000,
    password: "admin",
    dnsCacheCleared: 0,
    setupCheckRuns: 0,
  };
}

const g = globalThis as unknown as { __dockferryMockDb?: Db };
export function db(): Db {
  if (!g.__dockferryMockDb) g.__dockferryMockDb = createDb();
  return g.__dockferryMockDb;
}

/** 记录一条草稿改动 */
export function recordChange(resource: string, action: PendingChange["action"], summary: string) {
  db().changes.push({ id: uid("chg-"), resource, action, summary, at: new Date().toISOString() });
}

/** 立即生效的修改（不进草稿）：同时写入 draft 与 applied */
export function mutateBoth(fn: (s: ConfigState) => void) {
  fn(db().draft);
  fn(db().applied);
}

export function applyDraft(): Snapshot {
  const d = db();
  const meta: Snapshot = {
    id: uid("snap-"),
    createdAt: new Date().toISOString(),
    reason: `应用前自动快照（${d.changes.length} 项改动）`,
    sizeBytes: buildConfigJson(d.applied).length,
    changes: d.changes.length,
    auto: true,
  };
  d.snapshots.unshift({ meta, state: clone(d.applied) });
  d.applied = clone(d.draft);
  d.changes = [];
  return meta;
}

export function discardDraft() {
  const d = db();
  d.draft = clone(d.applied);
  d.changes = [];
}

export function restoreState(state: ConfigState) {
  const d = db();
  d.applied = clone(state);
  d.draft = clone(state);
  d.changes = [];
}

/* ------------------------------------------------------------------ */
/* 由状态生成 sing-box config.json                                       */
/* ------------------------------------------------------------------ */
function nodeOutbound(n: Node): Record<string, unknown> {
  const base = { type: n.protocol, tag: n.name, server: n.server, server_port: n.port };
  const tls = (enabled: boolean, sni: string, extra: Record<string, unknown> = {}) =>
    enabled ? { tls: { enabled: true, server_name: sni || undefined, ...extra } } : {};
  const transport = (t: string, path?: string) =>
    t === "tcp" ? {} : { transport: t === "grpc" ? { type: "grpc", service_name: path } : { type: t, path } };
  switch (n.protocol) {
    case "vmess":
      return { ...base, uuid: n.uuid, alter_id: n.alterId, security: n.security, ...tls(n.tls, n.sni), ...transport(n.transport, n.path) };
    case "vless":
      return {
        ...base, uuid: n.uuid, flow: n.flow || undefined,
        ...tls(n.tls, n.sni, {
          utls: { enabled: true, fingerprint: n.fingerprint },
          ...(n.reality ? { reality: { enabled: true, public_key: n.publicKey, short_id: n.shortId } } : {}),
        }),
        ...transport(n.transport),
      };
    case "trojan":
      return { ...base, password: "******", ...tls(true, n.sni, { insecure: n.insecure || undefined }), ...transport(n.transport) };
    case "shadowsocks":
      return { ...base, method: n.method, password: "******", plugin: n.plugin || undefined };
    case "hysteria2":
      return {
        ...base, password: "******", up_mbps: n.upMbps, down_mbps: n.downMbps,
        ...(n.obfsPassword ? { obfs: { type: "salamander", password: "******" } } : {}),
        ...tls(true, n.sni, { insecure: n.insecure || undefined }),
      };
    case "tuic":
      return { ...base, uuid: n.uuid, password: "******", congestion_control: n.congestion, ...tls(true, n.sni, { alpn: n.alpn.split(",") }) };
    case "anytls": {
      const alpn = n.alpn.split(",").map((a) => a.trim()).filter(Boolean);
      return {
        ...base, password: "******",
        ...tls(true, n.sni, {
          alpn: alpn.length ? alpn : undefined,
          utls: n.fingerprint ? { enabled: true, fingerprint: n.fingerprint } : undefined,
          insecure: n.insecure || undefined,
        }),
      };
    }
    case "wireguard":
      return { ...base, local_address: [n.localAddress], private_key: "******", peer_public_key: n.peerPublicKey, mtu: n.mtu };
    case "socks":
      return { ...base, version: "5", username: n.username || undefined, password: n.password ? "******" : undefined };
    case "http":
      return { ...base, username: n.username || undefined, password: n.password ? "******" : undefined, ...tls(n.tls, "") };
  }
}

export function groupMembers(s: ConfigState, gr: Group): string[] {
  const enabled = s.nodes.filter((n) => n.enabled);
  let members = [...gr.members];
  if (gr.filter) {
    try {
      members = [...members, ...matchedNodes(gr, enabled)];
    } catch {
      /* 非法正则：忽略 */
    }
  }
  const valid = new Set([...enabled.map((n) => n.name), ...s.groups.map((x) => x.tag), "direct"]);
  return [...new Set(members)].filter((m) => valid.has(m));
}

export function buildConfig(s: ConfigState): Record<string, unknown> {
  const ruleOut = (r: Rule) => {
    const cond = (type: string, values: string[]) => {
      if (type === "port") return { port_range: values.filter((v) => v.includes("-")).map((v) => v.replace("-", ":")), port: values.filter((v) => !v.includes("-")).map(Number) };
      if (type === "geosite" || type === "geoip") return { rule_set: values.map((v) => `${type}-${v}`) };
      return { [type]: values };
    };
    const action = r.outbound === "block" ? { action: "reject" } : { action: "route", outbound: r.outbound };
    if (r.type === "logical")
      return { type: "logical", mode: r.logicalMode, rules: r.conditions.map((c) => cond(c.type, c.values)), invert: r.invert || undefined, ...action };
    return { ...cond(r.type, r.values), invert: r.invert || undefined, ...action };
  };
  // 与 Go 生成器一致：出站域名用第一个直连上游解析，没有就用系统解析器
  const direct = s.dnsServers.filter((d) => d.enabled && (!d.detour || d.detour === "direct") && /^(?:\w+:\/\/)?(?:\d+\.|\[)/.test(d.address));
  const directResolver = direct.find((d) => d.group === "bootstrap")?.tag ?? direct[0]?.tag ?? "local";
  const config: Record<string, unknown> = {
    log: { level: s.settings.logLevel, timestamp: true },
    dns: {
      servers: [
        ...s.dnsServers.filter((d) => d.enabled).map((d) => ({ tag: d.tag, type: d.type === "doh" ? "https" : d.type === "dot" ? "tls" : d.type === "doq" ? "quic" : d.type, server: d.address.replace(/^\w+:\/\//, "").replace(/\/.*$/, ""), detour: d.detour === "direct" ? undefined : d.detour })),
        ...(s.dnsConfig.fakeip.enabled ? [{ tag: "fakeip", type: "fakeip", inet4_range: s.dnsConfig.fakeip.inet4Range, inet6_range: s.dnsConfig.fakeip.inet6Range }] : []),
        { tag: "local-hosts", type: "hosts", predefined: Object.fromEntries(s.dnsRecords.filter((r) => r.enabled && (r.type === "A" || r.type === "AAAA")).map((r) => [r.domain, r.value])) },
        ...(directResolver === "local" ? [{ tag: "local", type: "local" }] : []),
      ],
      rules: [
        ...s.dnsRules.filter((r) => r.enabled).map((r) => ({ [r.matchType]: r.values, server: r.server, disable_cache: r.disableCache || undefined })),
        ...(s.dnsConfig.fakeip.enabled ? [{ query_type: ["A", "AAAA"], server: "fakeip" }] : []),
      ],
      final: s.dnsConfig.finalServer || s.dnsServers.find((d) => d.enabled)?.tag || "local",
      strategy: s.dnsConfig.strategy,
      disable_cache: !s.dnsConfig.cacheEnabled,
      optimistic: s.dnsConfig.cacheEnabled ? { enabled: true, timeout: "30s" } : undefined,
      timeout: "5s",
      client_subnet: s.dnsConfig.ecs.enabled ? s.dnsConfig.ecs.subnet : undefined,
    },
    inbounds: [
      { type: "mixed", tag: "mixed-in", listen: s.settings.allowLan ? "0.0.0.0" : "127.0.0.1", listen_port: s.settings.mixedPort },
      { type: "tproxy", tag: "tproxy-in", listen: "::", listen_port: s.settings.tproxyPort },
      { type: "direct", tag: "dns-in", listen: "0.0.0.0", listen_port: 1053 },
    ],
    outbounds: [
      ...s.groups.map((gr) => {
        const members = groupMembers(s, gr);
        const common = { tag: gr.tag, outbounds: members };
        if (gr.type === "selector") return { type: "selector", ...common, default: gr.selected ?? undefined };
        if (gr.type === "loadbalance") return { type: "urltest", ...common, url: gr.testUrl, interval: `${gr.intervalSec}s`, tolerance: 9999, _note: "loadbalance 由 dockferry-core 展开" };
        return { type: "urltest", ...common, url: gr.testUrl, interval: `${gr.intervalSec}s`, tolerance: gr.toleranceMs };
      }),
      ...s.nodes.filter((n) => n.enabled).map((n) => ({ ...nodeOutbound(n), domain_resolver: directResolver })),
      { type: "direct", tag: "direct" },
    ],
    route: {
      rules: [
        { action: "sniff", override_destination: s.settings.sniffOverrideDestination || undefined },
        { protocol: "dns", action: "hijack-dns" },
        { ip_is_private: true, action: "route", outbound: "direct" },
        { ip_cidr: ["100.64.0.0/10", "169.254.0.0/16", "fe80::/10"], action: "route", outbound: "direct" },
        ...(s.settings.mode === "direct"
          ? [{ action: "route", outbound: "direct" }]
          : s.settings.mode === "global"
            ? [{ action: "route", outbound: "节点选择" }]
            : s.rules.filter((r) => r.enabled).map(ruleOut)),
        ...(s.settings.mode === "rule" ? db().containers.flatMap((c) => {
          const ip = c.networks.find((n) => n.proxy)?.ip;
          return c.proxied && ip && c.outbound !== "rule" ? [{ source_ip_cidr: [ip + "/32"], action: "route", outbound: c.outbound }] : [];
        }) : []),
      ],
      rule_set: s.rulesets.map((rs) => ({ type: "remote", tag: rs.tag, format: rs.format, url: rs.url, ...(rs.detour && rs.detour !== "direct" ? { http_client: { detour: rs.detour } } : {}), update_interval: `${rs.updateIntervalHours}h` })),
      final: "节点选择",
      default_domain_resolver: directResolver,
      auto_detect_interface: true,
    },
    experimental: {
      cache_file: { enabled: true, path: "dockferry.db" },
      clash_api: { external_controller: "127.0.0.1:9090" },
    },
  };
  if (s.override.enabled) {
    try {
      deepMerge(config, JSON.parse(s.override.json) as Record<string, unknown>);
    } catch {
      /* 覆盖片段非法时忽略（校验会报错） */
    }
  }
  return config;
}

function deepMerge(target: Record<string, unknown>, src: Record<string, unknown>) {
  for (const [k, v] of Object.entries(src)) {
    const t = target[k];
    if (v && typeof v === "object" && !Array.isArray(v) && t && typeof t === "object" && !Array.isArray(t)) {
      deepMerge(t as Record<string, unknown>, v as Record<string, unknown>);
    } else target[k] = v;
  }
}

export const buildConfigJson = (s: ConfigState) => JSON.stringify(buildConfig(s), null, 2);
