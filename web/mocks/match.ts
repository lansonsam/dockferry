import type { Condition, Rule } from "@/schemas/rule";
import { type ConfigState, groupMembers } from "./db";

export const CN_DOMAINS = ["baidu.com", "qq.com", "aliyun.com", "taobao.com", "bilibili.com", "jd.com", "163.com", "douban.com", "mi.com", "zhihu.com", "weibo.com", "alicdn.com", "bdstatic.com", "tencent-cloud.net", "mirrors.ustc.edu.cn"];
export const ADS_DOMAINS = ["doubleclick.net", "googlesyndication.com", "app-measurement.com", "googleadservices.com", "adservice.google.com", "ads.yahoo.com", "analytics.tiktok.com", "pagead2.googlesyndication.com", "umeng.com", "ad.xiaomi.com"];
const NETFLIX = ["netflix.com", "nflxvideo.net", "nflximg.net", "nflxext.com"];

const isIp = (s: string) => /^\d{1,3}(\.\d{1,3}){3}$/.test(s);
const ipToInt = (ip: string) => ip.split(".").reduce((a, o) => (a << 8) + Number(o), 0) >>> 0;
export function inCidr(ip: string, cidr: string): boolean {
  if (!isIp(ip)) return false;
  const [net, bitsStr] = cidr.split("/");
  if (!isIp(net)) return false;
  const bits = Number(bitsStr ?? 32);
  const mask = bits === 0 ? 0 : (~0 << (32 - bits)) >>> 0;
  return (ipToInt(ip) & mask) === (ipToInt(net) & mask);
}
const suffix = (host: string, s: string) => host === s || host.endsWith(`.${s}`);
const isCn = (host: string) => host.endsWith(".cn") || CN_DOMAINS.some((d) => suffix(host, d));
const isPrivate = (host: string) => /\.(lan|local|home\.arpa)$/.test(host) || host === "localhost";
const isCnIp = (ip: string) => ["39.156.0.0/16", "110.242.0.0/16", "47.246.0.0/16", "120.232.0.0/16", "114.114.0.0/16", "223.5.0.0/16"].some((c) => inCidr(ip, c));

/** 模拟 DNS 解析 */
export function fakeResolve(host: string): string {
  if (isIp(host)) return host;
  if (isPrivate(host)) return "192.168.50.31";
  let h = 0;
  for (const ch of host) h = (h * 31 + ch.charCodeAt(0)) >>> 0;
  if (isCn(host)) return `39.156.${h % 255}.${(h >> 8) % 255}`;
  return `104.${16 + (h % 16)}.${(h >> 8) % 255}.${(h >> 16) % 255}`;
}

function matchRuleset(tag: string, host: string, ip: string): boolean {
  switch (tag) {
    case "geosite-private":
      return isPrivate(host);
    case "geosite-cn":
      return isCn(host);
    case "geoip-cn":
      return isCnIp(ip);
    case "geosite-category-ads-all":
      return ADS_DOMAINS.some((d) => suffix(host, d));
    case "geosite-netflix":
      return NETFLIX.some((d) => suffix(host, d));
    case "geosite-geolocation-!cn":
      return !isIp(host) && !isCn(host) && !isPrivate(host);
    case "geosite-openai":
      return ["openai.com", "chatgpt.com"].some((d) => suffix(host, d));
    case "geosite-youtube":
      return ["youtube.com", "googlevideo.com", "ytimg.com"].some((d) => suffix(host, d));
    case "geosite-github":
      return ["github.com", "githubusercontent.com"].some((d) => suffix(host, d));
    default:
      return false;
  }
}

function matchCondition(c: Condition, host: string, ip: string, sourceIp: string, port: number): boolean {
  const vs = c.values;
  switch (c.type) {
    case "domain":
      return vs.includes(host);
    case "domain_suffix":
      return vs.some((v) => suffix(host, v.replace(/^\./, "")));
    case "domain_keyword":
      return vs.some((v) => host.includes(v));
    case "domain_regex":
      return vs.some((v) => {
        try {
          return new RegExp(v).test(host);
        } catch {
          return false;
        }
      });
    case "geosite":
      return vs.some((v) => (v === "cn" ? isCn(host) : v === "private" ? isPrivate(host) : matchRuleset(`geosite-${v}`, host, ip)));
    case "geoip":
      return vs.some((v) => (v === "cn" ? isCnIp(ip) : v === "private" ? inCidr(ip, "192.168.0.0/16") || inCidr(ip, "10.0.0.0/8") : false));
    case "ip_cidr":
      return vs.some((v) => inCidr(ip, v));
    case "source_ip_cidr":
      return vs.some((v) => inCidr(sourceIp, v));
    case "port":
      if (port === 0) return false;
      return vs.some((v) => {
        const [a, b] = v.split("-").map(Number);
        return b ? port >= a && port <= b : port === a;
      });
    case "rule_set":
      return vs.some((v) => matchRuleset(v, host, ip));
  }
}

export function ruleMatches(r: Rule, host: string, ip: string, sourceIp: string, port: number, preview = false): boolean {
  const evaluate = (c: Condition) => {
    if (preview && (["geosite", "geoip", "rule_set"].includes(c.type) ||
      (c.type === "port" && port === 0) || (c.type === "source_ip_cidr" && !sourceIp))) return null;
    return matchCondition(c, host, ip, sourceIp, port);
  };
  let m: boolean | null;
  if (r.type === "logical") {
    const res = r.conditions.map(evaluate);
    const decisive = r.logicalMode === "or";
    m = res.includes(decisive) ? decisive : res.includes(null) ? null : !decisive;
  } else {
    m = evaluate({ type: r.type, values: r.values });
  }
  if (m === null) return false;
  return r.invert ? !m : m;
}

/** 解析出站链路：策略组 → 选中成员 → … → 节点 */
export function resolveChain(s: ConfigState, outbound: string, depth = 0, preview = false): string[] {
  if (outbound === "direct" || outbound === "block" || depth > 6) return [outbound];
  const gr = s.groups.find((x) => x.tag === outbound);
  if (!gr) return [outbound];
  if (preview) {
    return gr.type === "selector" && gr.selected
      ? [outbound, ...resolveChain(s, gr.selected, depth + 1, true)]
      : [outbound];
  }
  const members = groupMembers(s, gr);
  let next = gr.selected && members.includes(gr.selected) ? gr.selected : members[0];
  if (gr.type === "urltest" || gr.type === "fallback") {
    const best = members
      .map((m) => s.nodes.find((n) => n.name === m))
      .filter((n): n is NonNullable<typeof n> => !!n && n.latency !== null && n.latency > 0)
      .sort((a, b) => (a.latency ?? 0) - (b.latency ?? 0))[0];
    if (gr.type === "urltest" && best) next = best.name;
  }
  if (!next) return [outbound, "direct"];
  return [outbound, ...resolveChain(s, next, depth + 1)];
}

export function routeFor(s: ConfigState, host: string, sourceIp: string, port: number, preview = false) {
  const ip = fakeResolve(host);
  if (!preview && s.settings.mode === "direct") return { ip, rule: null, index: null, outbound: "direct", chain: ["direct"], trace: [] };
  if (!preview && s.settings.mode === "global")
    return { ip, rule: null, index: null, outbound: "节点选择", chain: resolveChain(s, "节点选择"), trace: [] };
  const trace: { ruleId: string; index: number; matched: boolean; reason: string }[] = [];
  const enabled = s.rules.filter((r) => r.enabled);
  for (let i = 0; i < enabled.length; i++) {
    const r = enabled[i];
    const ok = ruleMatches(r, host, ip, sourceIp, port, preview);
    trace.push({ ruleId: r.id, index: s.rules.indexOf(r), matched: ok, reason: ok ? "命中" : "不匹配" });
    if (ok) return { ip, rule: r, index: s.rules.indexOf(r), outbound: r.outbound, chain: resolveChain(s, r.outbound, 0, preview), trace };
  }
  // 预演和真实路由一样落到 route.final「节点选择」（Go 端 internal/api/rules/test.go 同步）
  const fallback = "节点选择";
  return { ip, rule: null, index: null, outbound: fallback, chain: resolveChain(s, fallback), trace };
}
