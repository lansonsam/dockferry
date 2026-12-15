import { ApiError, type Method } from "@/lib/api/client";
import type { Node, NodeInput } from "@/schemas/node";
import { defaultNodeInput, nodeSecretKeys, nodeWriteSchema, optionalNodeSecretFor, PROTOCOLS } from "@/schemas/node";
import type { Group } from "@/schemas/group";
import type { Rule } from "@/schemas/rule";

import type { Overview, Settings } from "@/schemas/system";
import type { TrafficGroupBy, TrafficRange } from "@/schemas/monitor";
import {
  applyDraft,
  buildConfigJson,
  type ConfigState,
  db,
  discardDraft,
  mutateBoth,
  recordChange,
  restoreState,
} from "./db";
import { closeConnections, CONTAINER_DOMAINS, emitSystemEvent, liveConnections, recentDnsFor } from "./live";
import { routeFor } from "./match";
import { dnsBypassContainer } from "./seed";
import { setupAdmin, setupCheck, setupClaim, setupComplete, setupNetwork, setupStatus } from "./setup";
import { daysAgo, randInt, rnd, sleep, uid } from "./random";

type Ctx = { params: Record<string, string>; query: URLSearchParams; body: unknown };
type Handler = (ctx: Ctx) => unknown | Promise<unknown>;

const routes: { method: Method; re: RegExp; keys: string[]; handler: Handler }[] = [];
function on(method: Method, pattern: string, handler: Handler) {
  const keys: string[] = [];
  const re = new RegExp(
    "^" + pattern.replace(/\//g, "\\/").replace(/:(\w+)/g, (_, k: string) => (keys.push(k), "([^/]+)")) + "$",
  );
  routes.push({ method, re, keys, handler });
}

const notFound = (what = "资源") => new ApiError(404, "NOT_FOUND", `${what}不存在`);
const ok = { ok: true as const };
const nowIso = () => new Date().toISOString();
const B = <T>(ctx: Ctx) => (ctx.body ?? {}) as T;

/* ------------------------------------------------------------------ */
/* 通用：草稿集合 CRUD                                                    */
/* ------------------------------------------------------------------ */
type CollKey = "nodes" | "subscriptions" | "groups" | "rules" | "rulesets" | "dnsServers" | "dnsRules" | "dnsRecords" | "dnsFilters";

function draftCrud<T extends { id: string }>(
  path: string,
  key: CollKey,
  opts: {
    label: string;
    nameOf: (item: T) => string;
    create: (input: Record<string, unknown>, s: ConfigState) => T;
    unique?: (item: T) => string;
    onDelete?: (item: T, s: ConfigState) => void;
    onRename?: (before: T, after: T, s: ConfigState) => void;
    secrets?: (item: T) => readonly string[];
    patch?: (item: T, patch: Record<string, unknown>) => T;
  },
) {
  const coll = () => db().draft[key] as unknown as T[];
  const masked = (item: T): T => {
    if (!opts.secrets) return item;
    const clone = { ...(item as object) } as Record<string, unknown>;
    for (const k of opts.secrets(item)) if (k in clone) clone[k] = "";
    return clone as T;
  };
  on("GET", path, () => coll().map(masked));
  on("GET", `${path}/:id`, ({ params }) => {
    const item = coll().find((x) => x.id === params.id);
    if (!item) throw notFound(opts.label);
    return masked(item);
  });
  on("POST", path, ({ body }) => {
    const item = opts.create(body as Record<string, unknown>, db().draft);
    if (opts.unique && coll().some((x) => opts.unique!(x) === opts.unique!(item)))
      throw new ApiError(409, "CONFLICT", opts.unique(item));
    coll().push(item);
    recordChange(opts.label, "create", `新增${opts.label}「${opts.nameOf(item)}」`);
    return masked(item);
  });
  on("PATCH", `${path}/:id`, ({ params, body }) => {
    const list = coll();
    const i = list.findIndex((x) => x.id === params.id);
    if (i < 0) throw notFound(opts.label);
    const before = list[i];
    const patch = body as Record<string, unknown>;
    const after = opts.patch ? opts.patch(before, patch) : { ...before, ...(patch as Partial<T>), id: before.id };
    if (opts.patch && opts.unique && list.some((x) => x.id !== before.id && opts.unique!(x) === opts.unique!(after)))
      throw new ApiError(409, "CONFLICT", opts.unique(after));
    list[i] = after;
    opts.onRename?.(before, after, db().draft);
    const patchKeys = Object.keys(body as object);
    const summary =
      patchKeys.length === 1 && patchKeys[0] === "enabled"
        ? `${(body as { enabled: boolean }).enabled ? "启用" : "禁用"}${opts.label}「${opts.nameOf(after)}」`
        : `修改${opts.label}「${opts.nameOf(after)}」`;
    recordChange(opts.label, "update", summary);
    return masked(after);
  });
  on("DELETE", `${path}/:id`, ({ params }) => {
    const list = coll();
    const i = list.findIndex((x) => x.id === params.id);
    if (i < 0) throw notFound(opts.label);
    const [item] = list.splice(i, 1);
    opts.onDelete?.(item, db().draft);
    recordChange(opts.label, "delete", `删除${opts.label}「${opts.nameOf(item)}」`);
    return ok;
  });
}

function reorder(key: CollKey, label: string) {
  return ({ body }: Ctx) => {
    const { ids } = body as { ids: string[] };
    const list = db().draft[key] as { id: string }[];
    const map = new Map(list.map((x) => [x.id, x]));
    const next = ids.map((id) => map.get(id)).filter((x): x is { id: string } => !!x);
    for (const x of list) if (!ids.includes(x.id)) next.push(x);
    (db().draft[key] as { id: string }[]) = next;
    recordChange(label, "reorder", `调整${label}顺序`);
    return ok;
  };
}

/* ------------------------------------------------------------------ */
/* 认证                                                                 */
/* ------------------------------------------------------------------ */
on("GET", "/auth/me", () => ({ username: "admin", mustChangePassword: false }));
on("GET", "/auth/sessions", () => db().sessions);
on("DELETE", "/auth/sessions/:id", ({ params }) => {
  const s = db().sessions.find((x) => x.id === params.id);
  if (!s) throw notFound("会话");
  if (s.current) throw new ApiError(400, "VALIDATION_FAILED", "不能踢出当前会话");
  db().sessions = db().sessions.filter((x) => x.id !== params.id);
  return ok;
});
on("POST", "/auth/password", (ctx) => {
  const { current, next } = B<{ current: string; next: string }>(ctx);
  if (current !== db().password) throw new ApiError(400, "INVALID_PASSWORD", "当前密码不正确");
  db().password = next;
  return ok;
});
on("GET", "/auth/tokens", () => db().tokens);
on("POST", "/auth/tokens", (ctx) => {
  const { name, scope } = B<{ name: string; scope: "read" | "write" }>(ctx);
  const secret = `gw_${scope[0]}_${Array.from({ length: 32 }, () => "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"[randInt(0, 56)]).join("")}`;
  const t = { id: uid("tok-"), name, scope, prefix: secret.slice(0, 9), createdAt: nowIso(), lastUsed: null };
  db().tokens.push(t);
  return { ...t, secret };
});
on("DELETE", "/auth/tokens/:id", ({ params }) => {
  db().tokens = db().tokens.filter((t) => t.id !== params.id);
  return ok;
});
on("GET", "/auth/access", () => db().access);
on("PUT", "/auth/access", (ctx) => (db().access = B(ctx)));

/* ------------------------------------------------------------------ */
/* 概览                                                                 */
/* ------------------------------------------------------------------ */
on("GET", "/overview", (): Overview => {
  const d = db();
  const conns = liveConnections();
  const bySource = new Map<string, number>();
  for (const c of conns) if (c.source) bySource.set(c.source, (bySource.get(c.source) ?? 0) + c.download + c.upload);
  const byNode = new Map<string, number>();
  for (const c of conns) {
    const n = c.chain.at(-1) ?? "direct";
    byNode.set(n, (byNode.get(n) ?? 0) + c.download + c.upload);
  }
  const top = (m: Map<string, number>) => [...m.entries()].sort((a, b) => b[1] - a[1]).slice(0, 5);
  const domains = Object.values(CONTAINER_DOMAINS).flat();
  return {
    core: { running: d.core.running, version: d.core.version, uptimeSec: d.core.running ? (Date.now() - d.coreStartedAt) / 1000 : 0 },
    mode: d.applied.settings.mode,
    containers: {
      proxied: d.containers.filter((c) => c.proxied).length,
      total: d.containers.length,
      running: d.containers.filter((c) => c.state === "running").length,
    },
    trafficToday: { direct: 14.2 * 1024 ** 3, proxy: 38.7 * 1024 ** 3 },
    trafficMonth: { direct: 412.5 * 1024 ** 3, proxy: 968.1 * 1024 ** 3 },
    activeConnections: conns.length,
    dns: { queriesToday: 48_213, blockRate: 0.087, cacheHitRate: 0.62 },
    top: {
      containers: top(bySource).map(([name, bytes]) => ({ name, bytes: bytes * 6 })),
      domains: domains
        .slice(0, 12)
        .map((domain, i) => ({ domain, count: Math.round(4800 / (i + 1.4)) + randInt(0, 40) }))
        .sort((a, b) => b.count - a.count)
        .slice(0, 5),
      nodes: top(byNode).filter(([n]) => n !== "direct").map(([name, bytes]) => ({ name, bytes: bytes * 6 })),
    },
  };
});
on("GET", "/egress-ip", async () => {
  await sleep(300);
  const s = db().applied;
  const chain = routeFor(s, "ip.sb", "172.30.0.11", 443).chain;
  const node = s.nodes.find((n) => n.name === chain.at(-1));
  const country: Record<string, string> = { HK: "中国香港", JP: "日本", SG: "新加坡", US: "美国", TW: "中国台湾", KR: "韩国", DE: "德国", GB: "英国", CN: "中国" };
  return {
    direct: { ip: "114.86.211.37", country: "中国 上海 电信", countryCode: "CN" },
    proxy: s.settings.mode === "direct" || !node ? null : { ip: `103.${100 + (node.name.length % 50)}.${node.port % 255}.${(node.id.length * 37) % 255}`, country: country[node.region] ?? "未知", countryCode: node.region || "UN" },
  };
});

/* ------------------------------------------------------------------ */
/* 节点                                                                 */
/* ------------------------------------------------------------------ */
const invalidNode = () => new ApiError(400, "VALIDATION_FAILED", "请求参数不正确");

function parseNodeWrite(fields: unknown): NodeInput {
  const result = nodeWriteSchema.safeParse(fields);
  if (!result.success) throw invalidNode();
  return result.data;
}

draftCrud<Node>("/nodes", "nodes", {
  label: "节点",
  nameOf: (n) => n.name,
  unique: (n) => n.name,
  create: (input) => ({
    ...parseNodeWrite(input), id: uid("node-"), enabled: input.enabled !== false, subscriptionId: null, latency: null, testedAt: null,
  }),
  secrets: (node) => nodeSecretKeys(node.protocol),
  patch: (before, patch) => {
    const { id, enabled, subscriptionId, latency, testedAt, ...saved } = before;
    const switching = "protocol" in patch && patch.protocol !== before.protocol;
    const fields: Record<string, unknown> = switching
      ? { name: saved.name, server: saved.server, port: saved.port, region: saved.region }
      : { ...saved };
    const secrets = nodeSecretKeys(before.protocol);
    for (const [key, value] of Object.entries(patch)) {
      if (value === null) {
        if (switching || key !== optionalNodeSecretFor(before.protocol)) throw invalidNode();
        fields[key] = "";
      } else if (switching || value !== "" || !secrets.includes(key)) {
        fields[key] = value;
      }
    }
    if ("enabled" in patch && typeof patch.enabled !== "boolean") throw invalidNode();
    return { ...parseNodeWrite(fields), id, enabled: typeof patch.enabled === "boolean" ? patch.enabled : enabled, subscriptionId, latency, testedAt };
  },
  onRename: (before, after, s) => {
    if (before.name === after.name) return;
    for (const gr of s.groups) gr.members = gr.members.map((m) => (m === before.name ? after.name : m));
  },
  onDelete: (n, s) => {
    for (const gr of s.groups) gr.members = gr.members.filter((m) => m !== n.name);
  },
});

function measure(n: Node): number | null {
  if (!n.enabled) return null;
  const base: Record<string, number> = { HK: 45, JP: 85, SG: 110, TW: 70, US: 190, KR: 95, DE: 260, GB: 280, CN: 18 };
  if (rnd() < 0.07) return -1;
  return Math.round((base[n.region] ?? 150) * (0.7 + rnd() * 0.9));
}
on("POST", "/nodes/delay", async (ctx) => {
  const { ids } = B<{ ids: string[] }>(ctx);
  await sleep(500 + ids.length * 25);
  const res: { id: string; latency: number | null; skipped?: boolean }[] = [];
  mutateBoth((s) => {
    for (const n of s.nodes) if (ids.includes(n.id)) {
      const existing = res.find((r) => r.id === n.id);
      if (!n.enabled || existing?.skipped) {
        if (!existing) res.push({ id: n.id, latency: null, skipped: true });
        continue;
      }
      const latency = existing ? existing.latency : measure(n);
      if (!existing) res.push({ id: n.id, latency });
      n.latency = latency;
      n.testedAt = nowIso();
    }
  });
  return res;
});

/** 解析分享链接（vmess:// vless:// trojan:// ss:// hysteria2:// tuic:// anytls:// socks:// http://） */
function parseLink(line: string): NodeInput | null {
  try {
    if (line.startsWith("vmess://")) {
      const j = JSON.parse(atob(line.slice(8))) as Record<string, string>;
      return { ...defaultNodeInput("vmess"), name: j.ps || "VMess", server: j.add, port: Number(j.port), uuid: j.id, path: j.path ?? "/", sni: j.sni ?? j.host ?? "", tls: j.tls === "tls", region: guessRegion(j.ps ?? "") } as NodeInput;
    }
    const u = new URL(line.replace(/^ss:\/\//, "ss-x://"));
    const proto = u.protocol.replace(":", "").replace("ss-x", "shadowsocks").replace("hy2", "hysteria2");
    if (!PROTOCOLS.includes(proto as (typeof PROTOCOLS)[number])) return null;
    const name = decodeURIComponent(u.hash.slice(1)) || `${proto}-${u.hostname}`;
    const base = { ...defaultNodeInput(proto as NodeInput["protocol"]), name, server: u.hostname, port: Number(u.port) || 443, region: guessRegion(name) } as Record<string, unknown>;
    const sp = u.searchParams;
    const user = decodeURIComponent(u.username);
    if (proto === "vless") Object.assign(base, { uuid: user, sni: sp.get("sni") ?? "", reality: sp.get("security") === "reality", publicKey: sp.get("pbk") ?? "", shortId: sp.get("sid") ?? "", flow: sp.get("flow") ?? "" });
    if (proto === "trojan" || proto === "hysteria2") Object.assign(base, { password: user, sni: sp.get("sni") ?? "" });
    if (proto === "tuic") Object.assign(base, { uuid: user, password: decodeURIComponent(u.password), sni: sp.get("sni") ?? "" });
    if (proto === "anytls") Object.assign(base, { password: user, sni: sp.get("sni") ?? "", alpn: sp.get("alpn") ?? "", fingerprint: sp.get("fp") ?? "", insecure: sp.get("insecure") === "1" });
    if (proto === "shadowsocks") {
      const [method, password] = (user.includes(":") ? user : atob(user)).split(":");
      Object.assign(base, { method, password });
    }
    if (proto === "socks" || proto === "http") Object.assign(base, { username: user, password: decodeURIComponent(u.password) });
    const parsed = nodeWriteSchema.safeParse(base);
    return parsed.success ? parsed.data : null;
  } catch {
    return null;
  }
}
function guessRegion(name: string) {
  const map: [RegExp, string][] = [[/香港|HK|Hong/i, "HK"], [/日本|JP|Tokyo|东京|大阪/i, "JP"], [/新加坡|SG|狮城/i, "SG"], [/台湾|TW/i, "TW"], [/美国|US|洛杉矶|圣何塞/i, "US"], [/韩国|KR|首尔/i, "KR"], [/德国|DE/i, "DE"], [/英国|UK|GB|伦敦/i, "GB"]];
  return map.find(([re]) => re.test(name))?.[1] ?? "";
}
on("POST", "/nodes/import", async (ctx) => {
  const { text, subscriptionId } = B<{ text: string; subscriptionId?: string }>(ctx);
  await sleep(300);
  let lines = text.split(/\s+/).filter(Boolean);
  if (lines.length === 1 && !lines[0].includes("://")) {
    try {
      lines = atob(lines[0]).split(/\s+/).filter(Boolean);
    } catch {
      /* 不是 base64 */
    }
  }
  const s = db().draft;
  const result = { added: 0, skipped: 0, errors: [] as string[] };
  for (const line of lines) {
    const input = parseLink(line);
    if (!input) {
      result.errors.push(`无法解析：${line.slice(0, 48)}${line.length > 48 ? "…" : ""}`);
      continue;
    }
    if (s.nodes.some((n) => n.name === input.name)) {
      result.skipped++;
      continue;
    }
    s.nodes.push({ ...input, id: uid("node-"), enabled: true, subscriptionId: subscriptionId ?? null, latency: null, testedAt: null } as Node);
    result.added++;
  }
  if (result.added) recordChange("节点", "create", `导入 ${result.added} 个节点`);
  return result;
});
on("POST", "/nodes/export", (ctx) => {
  const { ids } = B<{ ids: string[] }>(ctx);
  return db().draft.nodes.filter((n) => ids.includes(n.id)).map((n) => {
    const tag = encodeURIComponent(n.name);
    switch (n.protocol) {
      case "vmess":
        return "vmess://" + btoa(JSON.stringify({ v: "2", ps: "node", add: n.server, port: String(n.port), id: n.uuid, aid: "0", net: n.transport, path: n.path, tls: n.tls ? "tls" : "" }));
      case "vless":
        return `vless://${n.uuid}@${n.server}:${n.port}?security=${n.reality ? "reality" : n.tls ? "tls" : "none"}&sni=${n.sni}&flow=${n.flow}&pbk=${n.publicKey}&sid=${n.shortId}&fp=${n.fingerprint}#${tag}`;
      case "trojan":
        return `trojan://${encodeURIComponent(n.password)}@${n.server}:${n.port}?sni=${n.sni}#${tag}`;
      case "shadowsocks":
        return `ss://${btoa(`${n.method}:${n.password}`)}@${n.server}:${n.port}#${tag}`;
      case "hysteria2":
        return `hysteria2://${encodeURIComponent(n.password)}@${n.server}:${n.port}?sni=${n.sni}#${tag}`;
      case "tuic":
        return `tuic://${n.uuid}:${encodeURIComponent(n.password)}@${n.server}:${n.port}?sni=${n.sni}&congestion_control=${n.congestion}#${tag}`;
      case "anytls":
        return `anytls://${encodeURIComponent(n.password)}@${n.server}:${n.port}?sni=${n.sni}&alpn=${encodeURIComponent(n.alpn)}&fp=${n.fingerprint}${n.insecure ? "&insecure=1" : ""}#${tag}`;
      case "socks":
        return `socks://${n.username}:${n.password}@${n.server}:${n.port}#${tag}`;
      case "http":
        return `http://${n.username}:${n.password}@${n.server}:${n.port}#${tag}`;
      case "wireguard":
        return `wireguard://${encodeURIComponent(n.privateKey)}@${n.server}:${n.port}?publickey=${encodeURIComponent(n.peerPublicKey)}&address=${n.localAddress}#${tag}`;
    }
  });
});

/* ------------------------------------------------------------------ */
/* 订阅                                                                 */
/* ------------------------------------------------------------------ */
draftCrud("/subscriptions", "subscriptions", {
  label: "订阅",
  nameOf: (x: ConfigState["subscriptions"][number]) => x.name,
  unique: (x) => x.name,
  create: (input) => ({
    ...(input as Omit<ConfigState["subscriptions"][number], "id">),
    id: uid("sub-"),
    nodeCount: 0,
    lastUpdated: null,
    usage: null,
    history: [],
  }),
  onDelete: (sub, s) => {
    const removed = new Set(s.nodes.filter((n) => n.subscriptionId === sub.id).map((n) => n.name));
    s.nodes = s.nodes.filter((n) => n.subscriptionId !== sub.id);
    for (const gr of s.groups) gr.members = gr.members.filter((m) => !removed.has(m));
  },
});
on("POST", "/setup/subscription", async (ctx) => {
  const { name, url } = B<{ name: string; url: string }>(ctx);
  const s = db().draft;
  const id = "wizard-mock";
  const sub = s.subscriptions.find((x) => x.id === id);
  if (!sub) s.subscriptions.push({ id, name, url, enabled: true, autoUpdateHours: 24, include: "", exclude: "", renameRules: "", nodeCount: 0, lastUpdated: null, usage: null, history: [] });
  else if (sub.url !== url || sub.name !== name) {
    s.nodes = s.nodes.filter((n) => n.subscriptionId !== id);
    Object.assign(sub, { name, url, nodeCount: 0 });
  }
  const result = await refreshSubscription(id);
  if (!result.history[0]?.ok) throw new ApiError(502, "SUBSCRIPTION_FETCH_FAILED", "订阅下载失败");
  return { id, ok: true, nodeCount: result.nodeCount };
});
on("POST", "/subscriptions/:id/refresh", ({ params }) => refreshSubscription(params.id));
async function refreshSubscription(id: string) {
  await sleep(900);
  const s = db().draft;
  const sub = s.subscriptions.find((x) => x.id === id);
  if (!sub) throw notFound("订阅");
  const fail = !sub.enabled || sub.url.includes("gist.githubusercontent") || rnd() < 0.1;
  if (fail) {
    sub.history.unshift({ at: nowIso(), ok: false, nodeCount: 0, message: !sub.enabled ? "订阅已禁用" : sub.url.includes("gist") ? "HTTP 404 Not Found" : "TLS handshake timeout（经 节点选择 出站）" });
    return sub;
  }
  let added = 0;
  if (sub.nodeCount === 0) {
    const regions = ["HK", "JP", "SG", "US"];
    const names = ["香港", "日本", "新加坡", "美国"];
    for (let i = 0; i < 6; i++) {
      const ri = i % 4;
      s.nodes.push({
        ...defaultNodeInput("trojan"),
        name: `${sub.name.slice(0, 4)}-${names[ri]} ${String(i + 1).padStart(2, "0")}`,
        server: `${regions[ri].toLowerCase()}${i}.${new URL(sub.url).hostname}`,
        password: "mock-pass",
        region: regions[ri],
        id: uid("node-"),
        enabled: true,
        subscriptionId: sub.id,
        latency: null,
        testedAt: null,
      } as Node);
      added++;
    }
    recordChange("订阅", "update", `订阅「${sub.name}」更新：新增 ${added} 个节点`);
  }
  sub.nodeCount = s.nodes.filter((n) => n.subscriptionId === sub.id).length;
  sub.lastUpdated = nowIso();
  sub.usage = sub.usage ?? { upload: 0, download: 3.2 * 1024 ** 3, total: 100 * 1024 ** 3, expire: daysAgo(-30) };
  sub.usage.download += randInt(1, 200) * 1024 ** 2;
  sub.history.unshift({ at: nowIso(), ok: true, nodeCount: sub.nodeCount, message: added ? `更新成功，新增 ${added} 个节点` : `更新成功，${sub.nodeCount} 个节点，无变化` });
  sub.history = sub.history.slice(0, 20);
  // 订阅元信息（流量/历史）不影响配置，同步到 applied
  const a = db().applied.subscriptions.find((x) => x.id === sub.id);
  if (a) Object.assign(a, { lastUpdated: sub.lastUpdated, usage: structuredClone(sub.usage), history: structuredClone(sub.history) });
  return sub;
}

/* ------------------------------------------------------------------ */
/* 策略组                                                               */
/* ------------------------------------------------------------------ */
draftCrud<Group>("/groups", "groups", {
  label: "策略组",
  nameOf: (g) => g.tag,
  unique: (g) => g.tag,
  create: (input) => ({ ...(input as Omit<Group, "id" | "selected">), id: uid("grp-"), selected: ((input.members as string[]) ?? [])[0] ?? null }),
  onRename: (before, after, s) => {
    if (before.tag === after.tag) return;
    for (const gr of s.groups) gr.members = gr.members.map((m) => (m === before.tag ? after.tag : m));
    for (const r of s.rules) if (r.outbound === before.tag) r.outbound = after.tag;
  },
  onDelete: (g, s) => {
    for (const gr of s.groups) gr.members = gr.members.filter((m) => m !== g.tag);
  },
});
on("PUT", "/groups/order", reorder("groups", "策略组"));
on("PUT", "/groups/:id/selected", (ctx) => {
  const { member } = B<{ member: string }>(ctx);
  let out: Group | undefined;
  mutateBoth((s) => {
    const g = s.groups.find((x) => x.id === ctx.params.id);
    if (g) {
      g.selected = member;
      out = g;
    }
  });
  if (!out) throw notFound("策略组");
  return db().draft.groups.find((x) => x.id === ctx.params.id);
});
on("POST", "/groups/:id/delay", async ({ params, query }) => {
  const s = db().draft;
  const g = s.groups.find((x) => x.id === params.id);
  if (!g) throw notFound("策略组");
  if (query.get("mode") === "outbound") return [{ id: g.id, latency: randInt(15, 220) }];
  const { groupMembers } = await import("./db");
  const names = new Set(groupMembers(s, g));
  const ids = s.nodes.filter((n) => names.has(n.name)).map((n) => n.id);
  return handleMock("POST", "/nodes/delay", { ids });
});

/* ------------------------------------------------------------------ */
/* 路由规则 / 规则集                                                      */
/* ------------------------------------------------------------------ */
const ruleLabel = (r: Rule) =>
  r.type === "logical" ? `${r.logicalMode.toUpperCase()}(${r.conditions.length} 个条件) → ${r.outbound}` : `${r.type}: ${r.values.slice(0, 2).join(", ")}${r.values.length > 2 ? "…" : ""} → ${r.outbound}`;
draftCrud<Rule>("/rules", "rules", {
  label: "路由规则",
  nameOf: ruleLabel,
  create: (input) => ({ ...(input as Omit<Rule, "id" | "hits">), id: uid("rule-"), hits: 0 }),
});
on("PUT", "/rules/order", reorder("rules", "路由规则"));
on("POST", "/rules/test", (ctx) => {
  const { input, sourceIp } = B<{ input: string; sourceIp?: string }>(ctx);
  const raw = input.trim();
  const target = raw.toLowerCase().replace(/^[a-z][a-z\d+.-]*:\/\//, "").split(/[/?#]/)[0];
  if (!target) throw new ApiError(400, "VALIDATION_FAILED", "请输入有效的测试目标");
  const parts = /^(?:\[([^\]]+)\]|([^:]+))(?::(\d+))?$/.exec(target);
  const host = parts?.[1] ?? parts?.[2] ?? target;
  const port = Number(parts?.[3]);
  const r = routeFor(db().draft, host, sourceIp ?? "", port > 0 && port <= 65535 ? port : 0, true);
  // mock 没有真实规则集缓存：未命中且途中存在 geosite/geoip/rule_set 规则时按「无法确定」处理（与后端语义一致）。
  const unverifiable = (c: { type: string }) => ["geosite", "geoip", "rule_set"].includes(c.type);
  const inconclusive =
    !r.rule &&
    db().draft.rules.some(
      (x) => x.enabled && (unverifiable(x) || (x.type === "logical" && x.conditions.some(unverifiable))),
    );
  return { input: raw, resolvedIp: r.ip, matched: r.rule, index: r.index, outbound: r.outbound, chain: r.chain, trace: r.trace, inconclusive };
});

on("GET", "/rulesets", () => withUsage(db().draft).rulesets);
draftCrud("/rulesets", "rulesets", {
  label: "规则集",
  nameOf: (x: ConfigState["rulesets"][number]) => x.tag,
  unique: (x) => x.tag,
  create: (input) => ({ ...(input as Omit<ConfigState["rulesets"][number], "id">), id: uid("rs-"), entries: 0, lastUpdated: null, builtin: false, usedBy: 0 }),
  patch: (before, patch) => {
    const next = { ...before, ...patch };
    if (next.url !== before.url || next.format !== before.format || next.detour !== before.detour) {
      next.entries = 0;
      next.lastUpdated = null;
    }
    return next;
  },
});
on("POST", "/rulesets/:id/refresh", async ({ params }) => {
  const before = db().draft.rulesets.find((x) => x.id === params.id);
  if (!before) throw notFound("规则集");
  await sleep(700);
  const draft = db().draft;
  const rs = draft.rulesets.find((x) => x.id === params.id);
  if (!rs) throw notFound("规则集");
  if (rs !== before) throw new ApiError(409, "CONFLICT", "刷新期间规则集已变更，请重试");
  const updated = { ...rs, lastUpdated: nowIso(), entries: rs.entries || randInt(200, 30000) };
  draft.rulesets[draft.rulesets.indexOf(rs)] = updated;
  recordChange("规则集", "update", `缓存规则集「${updated.tag}」（${updated.entries} 条）`);
  withUsage(draft);
  return { ...updated, validation: rs.format === "binary" ? ("kernel" as const) : ("structure_only" as const) };
});
function withUsage(s: ConfigState) {
  for (const rs of s.rulesets)
    rs.usedBy =
      s.rules.filter((r) => (r.type === "rule_set" && r.values.includes(rs.tag)) || r.conditions.some((c) => c.type === "rule_set" && c.values.includes(rs.tag))).length +
      s.dnsRules.filter((r) => r.matchType === "rule_set" && r.values.includes(rs.tag)).length;
  return s;
}

/* ------------------------------------------------------------------ */
/* 容器 / 代理网络（立即生效）                                              */
/* ------------------------------------------------------------------ */
const injectedDns = new Map<string, string[]>();
on("GET", "/containers", () => db().containers);
on("GET", "/containers/:id", ({ params }) => {
  const c = db().containers.find((x) => x.id === params.id);
  if (!c) throw notFound("容器");
  const ip = c.networks.find((n) => n.proxy)?.ip ?? c.networks[0]?.ip ?? "";
  const heavy = ["qbittorrent", "jellyfin", "immich-machine-learning"].includes(c.name) ? 40 : 2;
  const configuredDns = injectedDns.get(c.name) ?? (c.name === "jellyfin" ? ["172.30.0.1"] : []);
  return {
    ...c,
    configuredDns,
    traffic24h: Array.from({ length: 24 }, (_, i) => {
      const h = new Date(Date.now() - (23 - i) * 3600_000);
      const night = h.getHours() >= 1 && h.getHours() <= 6 ? 2.5 : 1;
      return { t: h.toISOString(), up: Math.round(rnd() * heavy * 4e6 * night), down: Math.round(rnd() * heavy * 3e7 * night) };
    }),
    recentDns: c.proxied && c.state === "running" && c.name !== dnsBypassContainer ? recentDnsFor(c.name, ip).map((l) => ({ time: new Date(l.time).toISOString(), domain: l.domain, qtype: l.qtype, status: l.status, answer: l.answer })) : [],
    connections: liveConnections()
      .filter((x) => x.source === c.name)
      .slice(0, 30)
      .map((x) => ({ id: x.id, host: x.host || `${x.destIp}:${x.destPort}`, rule: x.rule, chain: x.chain.join(" → "), up: x.upload, down: x.download })),
    env: ["TZ=Asia/Shanghai", "PUID=1000", "PGID=1000", ...(c.name === "qbittorrent" ? ["WEBUI_PORT=8080"] : [])],
  };
});
on("PUT", "/containers/:id/proxy", async (ctx) => {
  await sleep(450);
  const { enabled, outbound } = B<{ enabled: boolean; outbound: string }>(ctx);
  const d = db();
  const c = d.containers.find((x) => x.id === ctx.params.id);
  if (!c) throw notFound("容器");
  if (enabled && c.state !== "running") throw new ApiError(409, "VALIDATION_FAILED", "容器未运行，无法加入 dockferry-net");
  if (enabled && c.networks.some((n) => n.name === "host")) throw new ApiError(409, "VALIDATION_FAILED", "host 网络模式的容器无法加入 dockferry-net");
  if (d.network.status === "missing") throw new ApiError(409, "NETWORK_MISSING", "");
  if (enabled && !c.proxied) {
    const used = new Set(d.containers.flatMap((x) => x.networks.filter((n) => n.proxy).map((n) => n.ip)));
    let i = 30;
    while (used.has(`172.30.0.${i}`)) i++;
    c.networks.unshift({ name: d.network.name, ip: `172.30.0.${i}`, proxy: true });
  }
  if (!enabled) c.networks = c.networks.filter((n) => !n.proxy);
  c.proxied = enabled;
  c.outbound = outbound;
  d.network.members = d.containers.filter((x) => x.proxied).length;
  return c;
});
on("POST", "/containers/:id/restart", async ({ params }) => {
  await sleep(1200);
  const c = db().containers.find((x) => x.id === params.id);
  if (!c) throw notFound("容器");
  c.state = "running";
  c.status = "Up 1 second";
  return ok;
});
on("POST", "/containers/:id/dns/inject", async ({ params }) => {
  await sleep(900);
  const d = db();
  const c = d.containers.find((x) => x.id === params.id);
  if (!c) throw notFound("容器");
  if (c.composeProject) {
    throw new ApiError(
      400,
      "VALIDATION_FAILED",
      `容器由 compose 管理：重建出的新容器在下次 compose up 时会被替换回旧配置，请在 compose 文件里写 dns: ["${d.network.gateway}"] 后重建`,
    );
  }
  if (!c.proxied) {
    throw new ApiError(409, "CONFLICT", `容器尚未加入代理网络 ${d.network.name}，请先加入后再注入 DNS`);
  }
  const cur = injectedDns.get(c.name) ?? (c.name === "jellyfin" ? ["172.30.0.1"] : []);
  if (cur.length === 1 && cur[0] === d.network.gateway) {
    throw new ApiError(400, "VALIDATION_FAILED", `容器 DNS 已经是 ${d.network.gateway}，无需注入`);
  }
  injectedDns.set(c.name, [d.network.gateway]);
  c.id = `${c.id.slice(0, 8)}${Math.floor(Math.random() * 9000 + 1000)}`;
  c.status = "Up 1 second";
  return { id: c.id };
});
on("GET", "/network", () => ({ ...db().network, checkedAt: nowIso() }));
on("PUT", "/network", async (ctx) => {
  await sleep(600);
  const d = db();
  const input = B<Partial<ConfigState["settings"]> & Record<string, unknown>>(ctx);
  Object.assign(d.network, input);
  d.network.status = "drift";
  d.network.drift = ["配置已修改，需要「修复」以重建 dockferry-net（容器会被短暂断开）"];
  return d.network;
});
on("POST", "/network/repair", async () => {
  await sleep(1500);
  const n = db().network;
  n.status = "ok";
  n.drift = [];
  n.nftables = n.nftables.map((r) => ({ ...r, ok: true }));
  return n;
});
on("GET", "/network/auto-join", () => db().autoJoin);
on("PUT", "/network/auto-join", (ctx) => (db().autoJoin = B(ctx)));

/* ------------------------------------------------------------------ */
/* DNS                                                                  */
/* ------------------------------------------------------------------ */
draftCrud("/dns/servers", "dnsServers", {
  label: "DNS 上游",
  nameOf: (x: ConfigState["dnsServers"][number]) => x.tag,
  unique: (x) => x.tag,
  create: (input) => ({ ...(input as Omit<ConfigState["dnsServers"][number], "id" | "latency">), id: uid("dns-"), latency: null }),
});
on("POST", "/dns/servers/:id/test", async ({ params }) => {
  await sleep(400);
  let found = false;
  mutateBoth((s) => {
    const x = s.dnsServers.find((d) => d.id === params.id);
    if (!x) return;
    found = true;
    x.latency = rnd() < 0.05 ? -1 : x.group === "foreign" ? randInt(45, 160) : randInt(3, 30);
  });
  if (!found) throw notFound("DNS 上游");
  return db().draft.dnsServers.find((d) => d.id === params.id);
});
draftCrud("/dns/rules", "dnsRules", {
  label: "DNS 规则",
  nameOf: (x: ConfigState["dnsRules"][number]) => `${x.matchType}: ${x.values[0] ?? ""} → ${x.server}`,
  create: (input) => ({ ...(input as Omit<ConfigState["dnsRules"][number], "id">), id: uid("dr-") }),
});
on("PUT", "/dns/rules/order", reorder("dnsRules", "DNS 规则"));
draftCrud("/dns/records", "dnsRecords", {
  label: "本地记录",
  nameOf: (x: ConfigState["dnsRecords"][number]) => `${x.domain} ${x.type}`,
  create: (input) => ({ ...(input as Omit<ConfigState["dnsRecords"][number], "id">), id: uid("rec-") }),
});
on("POST", "/dns/records/import", (ctx) => {
  const { text } = B<{ text: string }>(ctx);
  const s = db().draft;
  let added = 0;
  let skipped = 0;
  for (const line of text.split(/\r?\n/)) {
    const l = line.replace(/#.*/, "").trim();
    if (!l) continue;
    const [ip, ...hosts] = l.split(/\s+/);
    const type = ip.includes(":") ? "AAAA" : "A";
    for (const h of hosts) {
      if (s.dnsRecords.some((r) => r.domain === h && r.type === type)) {
        skipped++;
        continue;
      }
      s.dnsRecords.push({ id: uid("rec-"), domain: h, type, value: ip, ttl: 600, enabled: true });
      added++;
    }
  }
  if (added) recordChange("本地记录", "create", `从 hosts 导入 ${added} 条本地记录`);
  return { added, skipped };
});
draftCrud("/dns/filters", "dnsFilters", {
  label: "过滤列表",
  nameOf: (x: ConfigState["dnsFilters"][number]) => x.name,
  create: (input) => ({ ...(input as Omit<ConfigState["dnsFilters"][number], "id" | "entries" | "lastUpdated">), id: uid("flt-"), entries: 0, lastUpdated: null }),
});
on("POST", "/dns/filters/:id/refresh", async ({ params }) => {
  await sleep(800);
  mutateBoth((s) => {
    const f = s.dnsFilters.find((x) => x.id === params.id);
    if (f) {
      f.entries = f.entries || randInt(5000, 90000);
      f.lastUpdated = nowIso();
    }
  });
  const f = db().draft.dnsFilters.find((x) => x.id === params.id);
  if (!f) throw notFound("过滤列表");
  return f;
});
on("GET", "/dns/config", () => db().draft.dnsConfig);
on("PATCH", "/dns/config", (ctx) => {
  const s = db().draft;
  const patch = B<Partial<ConfigState["dnsConfig"]>>(ctx);
  s.dnsConfig = { ...s.dnsConfig, ...patch };
  const labels: Record<string, string> = { fakeip: "FakeIP", antiPollution: "防污染策略", ecs: "ECS", blockMode: "拦截方式", customBlock: "自定义黑名单", customAllow: "自定义白名单", strategy: "解析策略", finalServer: "默认上游", cacheEnabled: "缓存", cacheSize: "缓存大小" };
  recordChange("DNS 设置", "update", `修改 DNS 设置：${Object.keys(patch).map((k) => labels[k] ?? k).join("、")}`);
  return s.dnsConfig;
});
on("GET", "/dns/stats", () => ({ queriesToday: 48_213 + randInt(0, 50), blockedToday: 4_195, blockRate: 0.087, cacheHitRate: 0.62, cacheEntries: Math.max(0, 3_218 - db().dnsCacheCleared), avgLatencyMs: 23.4 }));
on("GET", "/dns/cache", ({ query }) => {
  const q = (query.get("q") ?? "").toLowerCase();
  const domains = [...new Set(Object.values(CONTAINER_DOMAINS).flat())];
  const cleared = db().dnsCacheCleared > 0;
  const entries = (cleared ? domains.slice(0, 4) : domains)
    .filter((d) => d.includes(q))
    .flatMap((d, i) => [
      { domain: d, type: "A", answer: /baidu|aliyun|ustc/.test(d) ? `39.156.66.${i + 10}` : `198.18.0.${i + 20}`, ttl: (i * 37) % 600 + 5, hits: Math.round(900 / (i + 1)) },
      ...(i % 3 === 0 ? [{ domain: d, type: "AAAA", answer: "2606:4700::6810:84e5", ttl: (i * 53) % 300 + 5, hits: Math.round(120 / (i + 1)) }] : []),
    ]);
  return { total: cleared ? entries.length : 3_218, hitRate: 0.62, memoryBytes: (cleared ? 12 : 1_840) * 1024, entries };
});
on("DELETE", "/dns/cache", ({ query }) => {
  if (!query.get("domain")) db().dnsCacheCleared = 3_200;
  return ok;
});

/* ------------------------------------------------------------------ */
/* 连接 / 流量                                                           */
/* ------------------------------------------------------------------ */
on("DELETE", "/connections/:id", ({ params }) => (closeConnections([params.id]), ok));
on("DELETE", "/connections", (ctx) => ({ closed: closeConnections((ctx.body as { ids?: string[] } | undefined)?.ids) }));
on("GET", "/traffic/live", ({ query }) => {
  const win = Math.min(300, Math.max(1, Number(query.get("window") ?? 60) || 60));
  const now = Date.now();
  const points = Array.from({ length: win }, (_, i) => {
    const phase = (now / 1000 - (win - 1 - i)) * 0.18;
    const down = Math.round(1_200_000 + Math.sin(phase) * 750_000 + Math.cos(phase * 2.3) * 320_000 + 200_000);
    const up = Math.round(140_000 + Math.sin(phase * 1.4) * 85_000 + 60_000);
    return { t: now - (win - 1 - i) * 1000, up: Math.max(0, up), down: Math.max(0, down) };
  });
  return { points };
});
on("GET", "/traffic/history", ({ query }) => {
  const range = (query.get("range") ?? "24h") as TrafficRange;
  const groupBy = (query.get("groupBy") ?? "container") as TrafficGroupBy;
  const s = db().applied;
  const keys =
    groupBy === "container"
      ? ["qbittorrent", "jellyfin", "immich-machine-learning", "watchtower", "homeassistant", "其他"]
      : groupBy === "node"
        ? [...s.nodes.filter((n) => n.enabled).slice(0, 5).map((n) => n.name), "其他"]
        : ["节点选择", "下载专用", "流媒体", "AI 服务", "direct", "block"];
  const n = range === "24h" ? 24 : range === "7d" ? 7 * 24 / 6 : range === "30d" ? 30 : 12;
  const step = range === "24h" ? 3600_000 : range === "7d" ? 6 * 3600_000 : range === "30d" ? 86400_000 : 30 * 86400_000;
  const scale = step / 3600_000;
  const weights = keys.map((_, i) => 1 / (i + 1));
  const buckets = Array.from({ length: n }, (_, i) => {
    const t = new Date(Date.now() - (n - 1 - i) * step);
    const wave = range === "24h" ? 0.6 + Math.sin(((t.getHours() - 6) / 24) * Math.PI * 2) * 0.4 + 0.3 : 0.8 + rnd() * 0.4;
    const row: Record<string, number | string> = { t: t.toISOString() };
    keys.forEach((k, ki) => (row[k] = Math.round(weights[ki] * wave * scale * (0.6 + rnd() * 0.8) * 1.4e9 * (k === "block" ? 0.001 : 1))));
    return row as { t: string } & Record<string, number>;
  });
  const totals = keys.map((key) => {
    const down = buckets.reduce((sum, b) => sum + (b[key] as number), 0);
    return { key, down, up: Math.round(down * (key === "qbittorrent" || key === "下载专用" ? 0.35 : 0.06)) };
  });
  return { range, groupBy, keys, buckets, totals };
});

/* ------------------------------------------------------------------ */
/* 配置 / 草稿 / 快照                                                     */
/* ------------------------------------------------------------------ */
function check(json: string): { ok: boolean; output: string } {
  try {
    const cfg = JSON.parse(json) as { outbounds?: { tag: string; outbounds?: string[] }[]; route?: { rules?: { outbound?: string }[] } };
    const tags = new Set((cfg.outbounds ?? []).map((o) => o.tag));
    for (const o of cfg.outbounds ?? [])
      for (const m of o.outbounds ?? []) if (!tags.has(m)) return { ok: false, output: `FATAL[0000] initialize outbound[${o.tag}]: outbound not found: ${m}` };
    for (const [i, r] of (cfg.route?.rules ?? []).entries())
      if (r.outbound && !tags.has(r.outbound)) return { ok: false, output: `FATAL[0000] initialize route rule[${i}]: outbound not found: ${r.outbound}` };
    for (const o of cfg.outbounds ?? []) if (o.outbounds && o.outbounds.length === 0) return { ok: false, output: `FATAL[0000] initialize outbound[${o.tag}]: missing tags` };
    return { ok: true, output: "sing-box check: configuration OK" };
  } catch (e) {
    return { ok: false, output: `FATAL[0000] decode config: ${(e as Error).message}` };
  }
}
on("GET", "/config/pending", () => {
  const d = db();
  withUsage(d.draft);
  return { changes: d.changes, before: buildConfigJson(d.applied), after: buildConfigJson(d.draft) };
});
on("POST", "/config/apply", async () => {
  const d = db();
  if (d.changes.length === 0) throw new ApiError(400, "NOTHING_TO_APPLY", "");
  await sleep(900);
  const json = buildConfigJson(d.draft);
  const result = check(json);
  if (!result.ok) {
    emitSystemEvent("config.apply.failed", { error: result.output.split("\n")[0] });
    throw new ApiError(422, "CONFIG_CHECK_FAILED", result.output, result);
  }
  const t0 = performance.now();
  const snap = applyDraft();
  emitSystemEvent("config.applied", { revision: snap.id });
  return { ok: true, snapshotId: snap.id, check: result, durationMs: Math.round(performance.now() - t0) + 180 };
});
on("DELETE", "/config/pending", () => (discardDraft(), ok));
on("GET", "/config/current", () => {
  const json = buildConfigJson(db().applied);
  return { json, generatedAt: db().snapshots[0]?.meta.createdAt ?? nowIso(), check: check(json) };
});
on("POST", "/config/check", (ctx) => check(B<{ json: string }>(ctx).json));
on("GET", "/config/override", () => db().draft.override);
on("PUT", "/config/override", (ctx) => {
  const o = B<ConfigState["override"]>(ctx);
  try {
    JSON.parse(o.json);
  } catch (e) {
    throw new ApiError(400, "VALIDATION_FAILED", `覆盖片段不是合法 JSON：${(e as Error).message}`);
  }
  db().draft.override = o;
  recordChange("配置覆盖", "update", o.enabled ? "更新高级覆盖片段" : "关闭高级覆盖");
  return o;
});
on("GET", "/snapshots", () => db().snapshots.map((s) => s.meta));
on("POST", "/snapshots", (ctx) => {
  const { reason } = B<{ reason: string }>(ctx);
  const meta = { id: uid("snap-"), createdAt: nowIso(), reason: reason || "手动快照", sizeBytes: buildConfigJson(db().applied).length, changes: 0, auto: false };
  db().snapshots.unshift({ meta, state: structuredClone(db().applied) });
  return meta;
});
on("GET", "/snapshots/:id/diff", ({ params }) => {
  const s = db().snapshots.find((x) => x.meta.id === params.id);
  if (!s) throw notFound("快照");
  return { before: buildConfigJson(s.state), after: buildConfigJson(db().applied) };
});
on("POST", "/snapshots/:id/restore", async ({ params }) => {
  await sleep(800);
  const s = db().snapshots.find((x) => x.meta.id === params.id);
  if (!s) throw notFound("快照");
  restoreState(s.state);
  return ok;
});
on("DELETE", "/snapshots/:id", ({ params }) => {
  db().snapshots = db().snapshots.filter((x) => x.meta.id !== params.id);
  return ok;
});
// 与 Go 后端同一外层格式（internal/api/backup）；mock 的 tables 是前端状态形状，只供 mock 自己往返。
// 导出始终脱敏：节点凭据、订阅地址置空；导入时空凭据保留现有同 ID 节点的原值。
on("GET", "/export", () => {
  const tables = structuredClone(db().applied);
  for (const n of tables.nodes) for (const k of nodeSecretKeys(n.protocol)) if (k in n) (n as Record<string, unknown>)[k] = "";
  for (const sub of tables.subscriptions) sub.url = "";
  return {
    format: "dockferry-backup", version: 1, schemaVersion: 4, dockferryVersion: "mock", exportedAt: nowIso(),
    redacted: true, redactedFields: ["nodes.options（各协议凭据字段）", "subscriptions.url", "settings.override"], tables,
  };
});
on("POST", "/import", (ctx) => {
  const data = ctx.body as { format?: string; version?: number; tables?: Partial<ConfigState> };
  if (!data || data.format !== "dockferry-backup" || !data.tables) throw new ApiError(400, "IMPORT_INVALID", "不是 DockFerry 备份文件");
  if (data.version !== 1) throw new ApiError(400, "IMPORT_UNSUPPORTED", `备份格式版本 ${data.version} 不受支持，当前只支持 1`);
  const d = db();
  const next = { ...structuredClone(d.applied), ...structuredClone(data.tables) } as ConfigState;
  let missing = 0;
  for (const n of next.nodes ?? []) {
    const old = d.applied.nodes.find((o) => o.id === n.id && o.protocol === n.protocol) as Record<string, unknown> | undefined;
    for (const k of nodeSecretKeys(n.protocol)) {
      const rec = n as Record<string, unknown>;
      if (rec[k] === "" && old?.[k]) rec[k] = old[k];
      else if (rec[k] === "" && !old) missing++;
    }
  }
  d.draft = next;
  recordChange("backup", "update", "从备份导入配置");
  return { ok: true as const, revision: Date.now(), warnings: missing ? [`${missing} 个节点凭据为空，请在节点页补填`] : [] };
});

/* ------------------------------------------------------------------ */
/* 内核 / 设置                                                           */
/* ------------------------------------------------------------------ */
const mockBackendStartedAt = Date.now();
const coreView = () => ({
  backend: {
    version: "0.1.0",
    commit: "mock000000000000000000000000000000000000",
    commitShort: "mock0000",
    dirty: false,
    commitTime: "",
    buildTime: "",
    goVersion: "go1.27.4",
    platform: "linux/amd64",
    pid: 1,
    startedAt: new Date(mockBackendStartedAt).toISOString(),
    uptimeSec: (Date.now() - mockBackendStartedAt) / 1000,
    memoryBytes: 24 * 1024 * 1024,
    goroutines: 12,
    database: {
      driver: "sqlite",
      ready: true,
      healthy: true,
      error: "",
      description: "sqlite data/dockferry.db",
      serverVersion: "3.50.4",
      schemaVersion: 2,
      latestSchema: 2,
    },
    history: [{ at: new Date(mockBackendStartedAt).toISOString(), event: "后端启动（Mock）" }],
  },
  singbox: { ...db().core, uptimeSec: db().core.running ? (Date.now() - db().coreStartedAt) / 1000 : 0 },
});
on("GET", "/core", coreView);
on("POST", "/core/restart", async () => {
  await sleep(1500);
  db().coreStartedAt = Date.now();
  db().core.pid = randInt(3000, 9000);
  db().core.history.unshift({ at: nowIso(), event: "手动重启内核" });
  return ok;
});
on("POST", "/core/upgrade", async () => {
  await sleep(2500);
  const c = db().core;
  c.history.unshift({ at: nowIso(), event: `升级 ${c.version} → ${c.latestVersion}` });
  c.version = c.latestVersion;
  db().coreStartedAt = Date.now();
  return coreView();
});
on("POST", "/core/geo-update", async () => {
  await sleep(1800);
  const c = db().core;
  const v = new Date().toISOString().slice(0, 10).replace(/-/g, "");
  c.geo = c.geo.map((g) => ({ ...g, version: `${v}0`, updatedAt: nowIso() }));
  c.history.unshift({ at: nowIso(), event: "刷新 Geo 规则集缓存" });
  return coreView();
});
on("GET", "/settings", () => db().draft.settings);
on("PATCH", "/settings", (ctx) => {
  const patch = B<Partial<Settings>>(ctx);
  const keys = Object.keys(patch);
  if (keys.length === 1 && keys[0] === "mode") {
    // 切换代理模式：立即生效
    mutateBoth((s) => (s.settings.mode = patch.mode!));
    return db().draft.settings;
  }
  db().draft.settings = { ...db().draft.settings, ...patch };
  recordChange("常规设置", "update", `修改常规设置（${keys.length} 项）`);
  return db().draft.settings;
});

/* ------------------------------------------------------------------ */
/* 初始化向导                                                            */
/* ------------------------------------------------------------------ */
on("GET", "/setup/status", () => setupStatus());
on("POST", "/setup/claim", () => setupClaim());
on("POST", "/setup/check", () => setupCheck());
on("POST", "/setup/network", (ctx) => setupNetwork(B(ctx)));
on("POST", "/setup/admin", (ctx) => setupAdmin(B(ctx)));
on("POST", "/setup/complete", (ctx) => setupComplete(B(ctx)));

/* ------------------------------------------------------------------ */
/* 入口                                                                 */
/* ------------------------------------------------------------------ */
export async function handleMock(method: Method, path: string, body?: unknown): Promise<unknown> {
  await sleep(method === "GET" ? randInt(80, 260) : randInt(150, 400));
  const [pathname, search = ""] = path.split("?");
  const query = new URLSearchParams(search);
  // 精确路径优先（如 /groups/order 先于 /groups/:id）
  const candidates = routes.filter((r) => r.method === method && r.re.test(pathname));
  const route = candidates.find((r) => r.keys.length === 0) ?? candidates[0];
  if (!route) throw new ApiError(404, "NOT_FOUND", `${method} ${pathname}`);
  const m = route.re.exec(pathname)!;
  const params = Object.fromEntries(route.keys.map((k, i) => [k, decodeURIComponent(m[i + 1])]));
  const result = await route.handler({ params, query, body: body === undefined ? undefined : structuredClone(body) });
  // 返回副本，避免页面直接修改到内存数据
  return structuredClone(result);
}
