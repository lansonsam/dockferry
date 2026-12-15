import type { Connection, ConnectionsSnapshot, LogLine, SystemEvent, TrafficTick } from "@/schemas/monitor";
import type { DnsLog, DnsLogStatus } from "@/schemas/dns";
import { db } from "./db";
import { containerIpMap, dnsBypassContainer } from "./seed";
import { ADS_DOMAINS, fakeResolve, routeFor } from "./match";
import { pick, randInt, rnd, uid, weighted } from "./random";

/** 每个容器常访问的域名（让 DNS 日志、连接表看起来像真的） */
export const CONTAINER_DOMAINS: Record<string, string[]> = {
  jellyfin: ["api.themoviedb.org", "image.tmdb.org", "artworks.thetvdb.com", "api.opensubtitles.com", "repo.jellyfin.org", "www.omdbapi.com"],
  qbittorrent: ["tracker.opentrackr.org", "open.stealth.si", "tracker.torrent.eu.org", "router.bittorrent.com", "dht.transmissionbt.com", "tracker.dler.org"],
  sonarr: ["services.sonarr.tv", "skyhook.sonarr.tv", "api.github.com", "thexem.info"],
  radarr: ["api.radarr.video", "radarr.servarr.com", "image.tmdb.org", "api.trakt.tv"],
  prowlarr: ["prowlarr.servarr.com", "nyaa.si", "dmhy.org", "1337x.to", "eztvx.to"],
  homeassistant: ["api.nabucasa.com", "version.home-assistant.io", "alerts.home-assistant.io", "api.openweathermap.org", "time.cloudflare.com", "brands.home-assistant.io"],
  "immich-machine-learning": ["huggingface.co", "cdn-lfs.huggingface.co", "pypi.org", "files.pythonhosted.org"],
  watchtower: ["registry-1.docker.io", "auth.docker.io", "production.cloudflare.docker.com", "ghcr.io", "pkg-containers.githubusercontent.com"],
  "NAS 宿主机": ["mirrors.ustc.edu.cn", "www.baidu.com", "github.com", "objects.githubusercontent.com", "nas.lan", "jellyfin.home.lan"],
};
const COMMON = ["www.google.com", "connectivitycheck.gstatic.com", "time.apple.com", "dns.msftncsi.com", "www.bilibili.com", "mirrors.aliyun.com", "netflix.com", "openai.com"];

type Channel = "traffic" | "connections" | "logs" | "dns" | "events";
type Payload = { traffic: TrafficTick; connections: ConnectionsSnapshot; logs: LogLine[]; dns: DnsLog[]; events: SystemEvent };
type Listener<C extends Channel> = (msg: Payload[C]) => void;

const listeners: { [C in Channel]: Set<Listener<C>> } = {
  traffic: new Set(),
  connections: new Set(),
  logs: new Set(),
  dns: new Set(),
  events: new Set(),
};

let timer: ReturnType<typeof setInterval> | null = null;
let fastTimer: ReturnType<typeof setInterval> | null = null;
let conns: Connection[] = [];
let uploadTotal = 18.2 * 1024 ** 3;
let downloadTotal = 342.6 * 1024 ** 3;

function activeClients() {
  const d = db();
  const ipMap = containerIpMap(d.containers);
  const clients = d.containers
    .filter((c) => c.proxied && c.state === "running")
    .map((c) => ({ name: c.name, ip: c.networks.find((n) => n.proxy)?.ip ?? "" }))
    .filter((c) => c.ip);
  clients.push({ name: "NAS 宿主机", ip: "192.168.50.31" });
  return { clients, ipMap };
}

function newConnection(): Connection {
  const { clients } = activeClients();
  const c = pick(clients);
  const domains = CONTAINER_DOMAINS[c.name] ?? COMMON;
  const host = rnd() < 0.85 ? pick(domains) : pick(COMMON);
  const isBt = c.name === "qbittorrent" && rnd() < 0.5;
  const port = isBt ? randInt(6881, 6889) : pick([443, 443, 443, 80, 8443]);
  const route = routeFor(db().applied, host, c.ip, port);
  const heavy = c.name === "qbittorrent" || c.name === "jellyfin" || c.name === "immich-machine-learning";
  return {
    id: uid("c-"),
    start: Date.now() - randInt(0, 600_000),
    network: isBt || rnd() < 0.08 ? "udp" : "tcp",
    sourceIp: c.ip,
    source: c.name,
    host: isBt ? "" : host,
    destIp: route.ip,
    destPort: port,
    rule: route.rule ? `${route.rule.type}(${route.rule.type === "logical" ? route.rule.logicalMode : route.rule.values[0]})` : "final",
    chain: route.chain,
    upload: randInt(1_000, 2_000_000),
    download: randInt(5_000, heavy ? 900_000_000 : 20_000_000),
    upSpeed: 0,
    downSpeed: heavy && rnd() < 0.5 ? randInt(200_000, 6_000_000) : randInt(0, 80_000),
  };
}

function tickConnections() {
  const d = db();
  const validIps = new Set(activeClients().clients.map((c) => c.ip));
  conns = conns.filter((c) => validIps.has(c.sourceIp) && rnd() > 0.04);
  const target = 140;
  while (conns.length < target * (0.85 + rnd() * 0.3)) conns.push(newConnection());
  for (const c of conns) {
    c.upSpeed = Math.max(0, Math.round(c.upSpeed * 0.6 + rnd() * (c.downSpeed > 100_000 ? 60_000 : 4_000)));
    c.downSpeed = Math.max(0, Math.round(c.downSpeed * (0.75 + rnd() * 0.5)));
    if (c.downSpeed < 500 && rnd() < 0.05) c.downSpeed = randInt(10_000, 2_000_000);
    c.upload += c.upSpeed;
    c.download += c.downSpeed;
  }
  const up = conns.reduce((s, c) => s + c.upSpeed, 0);
  const down = conns.reduce((s, c) => s + c.downSpeed, 0);
  uploadTotal += up;
  downloadTotal += down;
  // 回写每个容器的实时速率
  for (const ct of d.containers) {
    const mine = conns.filter((c) => c.source === ct.name);
    ct.upSpeed = mine.reduce((s, c) => s + c.upSpeed, 0) + (ct.state === "running" && !ct.proxied ? randInt(0, 3000) : 0);
    ct.downSpeed = mine.reduce((s, c) => s + c.downSpeed, 0) + (ct.state === "running" && !ct.proxied ? randInt(0, 12000) : 0);
  }
  return { up, down };
}

/* ---------------- DNS 日志 ---------------- */
const QTYPES = [["A", 60], ["AAAA", 25], ["HTTPS", 10], ["TXT", 2], ["PTR", 3]] as const;
function newDnsLog(fixed?: { name: string; ip: string }): DnsLog {
  const d = db().applied;
  const c = fixed ?? pick(activeClients().clients.filter((client) => client.name !== dnsBypassContainer));
  const ads = rnd() < 0.09;
  const domain = ads ? pick(ADS_DOMAINS) : rnd() < 0.85 ? pick(CONTAINER_DOMAINS[c.name] ?? COMMON) : pick(COMMON);
  const qtype = weighted(QTYPES);
  const blocked = ads || d.dnsConfig.customBlock.some((b) => domain === b || domain.endsWith(b.replace(/^\*\./, ".")));
  const local = d.dnsRecords.find((r) => r.enabled && (r.domain === domain || (r.domain.startsWith("*.") && domain.endsWith(r.domain.slice(1)))));
  const isCn = /baidu|aliyun|bilibili|ustc/.test(domain);
  let status: DnsLogStatus = blocked ? "blocked" : local ? "ok" : rnd() < 0.42 ? "cached" : !isCn && d.dnsConfig.fakeip.enabled && qtype !== "TXT" && rnd() < 0.55 ? "fakeip" : "ok";
  if (status === "ok" && rnd() < 0.01) status = "error";
  const upstream = blocked ? "过滤器" : local ? "本地记录" : status === "cached" ? "缓存" : status === "fakeip" ? "fakeip" : isCn ? pick(["阿里 DoH", "腾讯 DoH"]) : pick(["Cloudflare DoH", "Cloudflare DoH", "Google DoT"]);
  const answer =
    status === "blocked"
      ? d.dnsConfig.blockMode === "nxdomain" ? "NXDOMAIN" : "0.0.0.0"
      : status === "error"
        ? "SERVFAIL"
        : local
          ? local.value
          : status === "fakeip"
            ? `198.18.${randInt(0, 3)}.${randInt(1, 254)}`
            : qtype === "AAAA"
              ? "2606:4700::6810:84e5"
              : qtype === "A" || qtype === "HTTPS"
                ? fakeResolve(domain)
                : "—";
  const durationMs = status === "cached" || status === "blocked" || local ? randInt(0, 1) : status === "fakeip" ? randInt(0, 2) : isCn ? randInt(8, 35) : randInt(40, 180);
  return { id: uid("q-"), time: Date.now(), clientIp: c.ip, client: c.name, domain, qtype, upstream, durationMs, answer, status };
}

/* ---------------- 日志 ---------------- */
function newLogLine(): LogLine {
  const conn = conns.length ? pick(conns) : newConnection();
  const level = weighted([["info", 70], ["debug", 18], ["warn", 9], ["error", 3]] as const);
  const id = randInt(100000000, 999999999);
  const target = `${conn.host || conn.destIp}:${conn.destPort}`;
  const msgs: Record<LogLine["level"], string[]> = {
    debug: [
      `[${id}] router: match[${randInt(0, 14)}] => ${conn.chain[0]}`,
      `dns: exchange ${conn.host || "example.com"}. IN A from ${conn.sourceIp}`,
      `[${id}] sniff: detected protocol tls, domain ${conn.host || "unknown"}`,
    ],
    info: [
      `[${id}] inbound/tproxy[tproxy-in]: inbound connection from ${conn.sourceIp}:${randInt(30000, 60000)}`,
      `[${id}] inbound/tproxy[tproxy-in]: inbound connection to ${target}`,
      `[${id}] outbound/${conn.chain.at(-1) === "direct" ? "direct" : "vless"}[${conn.chain.at(-1)}]: outbound connection to ${target}`,
      `dns: cached ${conn.host || "example.com"} IN A 300`,
    ],
    warn: [
      `outbound/urltest[自动选择]: url test 香港 03 · HKT: context deadline exceeded`,
      `[${id}] outbound/trojan[新加坡 01]: connection upload closed: broken pipe`,
      `dns: exchange failed for ${conn.host || "example.com"}: i/o timeout, fallback to next server`,
    ],
    error: [
      `[${id}] inbound/tproxy[tproxy-in]: process connection from ${conn.sourceIp}: dial tcp ${conn.destIp}:${conn.destPort}: connect: connection refused`,
      `outbound/hysteria2[日本 03 · Hy2]: handshake: timeout: no recent network activity`,
    ],
  };
  const roll = rnd();
  if (roll < 0.14) {
    const accessSamples: { level: LogLine["level"]; msg: string }[] = [
      { level: "info", msg: "POST /api/v1/config/apply 200 184.2ms · 192.168.50.10 [config]" },
      { level: "info", msg: "POST /api/v1/nodes/delay 200 612.0ms · 192.168.50.10 [nodes]" },
      { level: "info", msg: "GET /ws/logs 101 1.4ms · 192.168.50.10 [logs]" },
      { level: "debug", msg: "GET /api/v1/overview 200 2.8ms · 192.168.50.10 [overview]" },
      { level: "debug", msg: "GET /api/v1/containers 200 11.3ms · 192.168.50.10 [containers]" },
      { level: "warn", msg: "POST /api/v1/containers/c1/dns/inject 409 4.2ms · 192.168.50.10 [containers]" },
    ];
    const s = pick(accessSamples);
    return { id: uid("l-"), time: Date.now(), level: s.level, source: "access", message: s.msg };
  }
  if (roll < 0.22) {
    const gwMsgs = [
      "docker: container event start name=jellyfin",
      "watcher: dockferry-net members=8 nftables=ok",
      "gateway: synced tproxy rules (port=7894 dns=1053)",
    ];
    return { id: uid("l-"), time: Date.now(), level: "info", source: "gateway", message: pick(gwMsgs) };
  }
  if (roll < 0.28) {
    const dnsMsgs = [
      "DNS 前端已监听 0.0.0.0:1053，转发到 sing-box 127.0.0.1:1054",
      "过滤器 Anti-AD 已加载 48210 条规则",
    ];
    return { id: uid("l-"), time: Date.now(), level: "info", source: "dns", message: pick(dnsMsgs) };
  }
  const core = roll < 0.36;
  const coreMsgs = [
    "traffic: flushed hourly aggregates (rows=21)",
    "subscription: next refresh 机场 A · 主力 in 10h28m",
    "面板服务已启动；容器分流已启用",
  ];
  return {
    id: uid("l-"),
    time: Date.now(),
    level: core ? (rnd() < 0.85 ? "info" : "debug") : level,
    source: core ? "core" : "sing-box",
    message: core ? pick(coreMsgs) : pick(msgs[level]),
  };
}

/* ---------------- 调度 ---------------- */
function emit<C extends Channel>(ch: C, msg: Payload[C]) {
  for (const l of listeners[ch]) (l as Listener<C>)(msg);
}

function hasListeners() {
  return Object.values(listeners).some((s) => s.size > 0);
}

function start() {
  if (timer) return;
  if (conns.length === 0) for (let i = 0; i < 130; i++) conns.push(newConnection());
  timer = setInterval(() => {
    const t = tickConnections();
    emit("traffic", { t: Date.now(), ...t });
    emit("connections", { connections: conns.map((c) => ({ ...c })), uploadTotal, downloadTotal });
  }, 1000);
  fastTimer = setInterval(() => {
    if (listeners.dns.size) {
      const n = randInt(0, 4);
      if (n) emit("dns", Array.from({ length: n }, () => newDnsLog()));
    }
    if (listeners.logs.size) {
      const n = weighted([[0, 3], [1, 5], [2, 3], [4, 1]] as const);
      if (n) emit("logs", Array.from({ length: n }, () => newLogLine()));
    }
  }, 250);
}

function stopIfIdle() {
  if (hasListeners()) return;
  if (timer) clearInterval(timer);
  if (fastTimer) clearInterval(fastTimer);
  timer = fastTimer = null;
}

export function subscribe<C extends Channel>(ch: C, fn: Listener<C>): () => void {
  (listeners[ch] as Set<Listener<C>>).add(fn);
  start();
  return () => {
    (listeners[ch] as Set<Listener<C>>).delete(fn);
    stopIfIdle();
  };
}

/* ---------------- 给 REST mock 用 ---------------- */
/** 系统事件只由 mock 接口的真实动作触发（如应用配置），不定时造假事件 */
export function emitSystemEvent(topic: SystemEvent["topic"], payload?: SystemEvent["payload"]) {
  emit("events", { topic, time: Date.now(), payload });
}
export function closeConnections(ids?: string[]): number {
  const before = conns.length;
  conns = ids ? conns.filter((c) => !ids.includes(c.id)) : [];
  return before - conns.length;
}
export const liveConnections = () => conns;
/** 某个容器最近的 DNS 查询（容器详情抽屉用） */
export const recentDnsFor = (name: string, ip: string, n = 12) =>
  Array.from({ length: n }, () => newDnsLog({ name, ip })).map((l, i) => ({ ...l, time: Date.now() - i * randInt(2000, 40000) }));

