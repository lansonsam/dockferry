import { z } from "zod";
import { idSchema } from "./common";

export const dnsServerTypeSchema = z.enum(["udp", "tcp", "doh", "dot", "doq", "dhcp"]);
export const dnsServerGroupSchema = z.enum(["domestic", "foreign", "bootstrap"]);
export type DnsServerGroup = z.infer<typeof dnsServerGroupSchema>;
export const DNS_GROUP_LABEL: Record<DnsServerGroup, string> = {
  domestic: "国内",
  foreign: "国外",
  bootstrap: "Bootstrap",
};

export const dnsServerInputSchema = z.object({
  tag: z.string().min(1, "请输入名称").max(32),
  type: dnsServerTypeSchema,
  group: dnsServerGroupSchema,
  address: z.string().min(1, "请输入地址"),
  detour: z.string(),
  enabled: z.boolean(),
});
export type DnsServerInput = z.infer<typeof dnsServerInputSchema>;
export const dnsServerSchema = dnsServerInputSchema.extend({
  id: idSchema,
  latency: z.number().nullable(),
});
export type DnsServer = z.infer<typeof dnsServerSchema>;

export const dnsRuleInputSchema = z.object({
  matchType: z.enum(["domain", "domain_suffix", "domain_keyword", "geosite", "rule_set", "source_ip_cidr"]),
  values: z.array(z.string()).min(1, "至少填写一个匹配值"),
  server: z.string().min(1, "请选择上游"),
  disableCache: z.boolean(),
  enabled: z.boolean(),
});
export type DnsRuleInput = z.infer<typeof dnsRuleInputSchema>;
export const dnsRuleSchema = dnsRuleInputSchema.extend({ id: idSchema });
export type DnsRule = z.infer<typeof dnsRuleSchema>;

export const dnsRecordInputSchema = z.object({
  domain: z
    .string()
    .min(1, "请输入域名")
    .regex(/^(\*\.)?[a-z0-9_-]+(\.[a-z0-9_-]+)*$/i,"域名格式不正确（支持 *.home.lan 泛域名）"),
  type: z.enum(["A", "AAAA", "CNAME", "TXT"]),
  value: z.string().min(1, "请输入记录值"),
  ttl: z.number().int().min(0).max(86400),
  enabled: z.boolean(),
});
export type DnsRecordInput = z.infer<typeof dnsRecordInputSchema>;
export const dnsRecordSchema = dnsRecordInputSchema.extend({ id: idSchema });
export type DnsRecord = z.infer<typeof dnsRecordSchema>;

export const dnsFilterInputSchema = z.object({
  name: z.string().min(1, "请输入名称"),
  url: z.url("请输入有效地址"),
  format: z.enum(["adguard", "hosts"]),
  enabled: z.boolean(),
});
export type DnsFilterInput = z.infer<typeof dnsFilterInputSchema>;
export const dnsFilterSchema = dnsFilterInputSchema.extend({
  id: idSchema,
  entries: z.number(),
  lastUpdated: z.string().nullable(),
});
export type DnsFilter = z.infer<typeof dnsFilterSchema>;

/** DNS 全局设置（FakeIP、防污染、ECS、拦截方式、黑白名单） */
export const dnsConfigSchema = z.object({
  strategy: z.enum(["prefer_ipv4", "prefer_ipv6", "ipv4_only", "ipv6_only"]),
  finalServer: z.string(),
  fakeip: z.object({
    enabled: z.boolean(),
    inet4Range: z.string(),
    inet6Range: z.string(),
    exclude: z.array(z.string()),
  }),
  antiPollution: z.enum(["off", "foreign_first", "verify_cn_ip"]),
  ecs: z.object({ enabled: z.boolean(), subnet: z.string() }),
  blockMode: z.enum(["nxdomain", "zero_ip"]),
  customBlock: z.array(z.string()),
  customAllow: z.array(z.string()),
  cacheEnabled: z.boolean(),
  cacheSize: z.number().int().min(0),
});
export type DnsConfig = z.infer<typeof dnsConfigSchema>;

export const dnsStatsSchema = z.object({
  queriesToday: z.number(),
  blockedToday: z.number(),
  blockRate: z.number(),
  cacheHitRate: z.number(),
  cacheEntries: z.number(),
  avgLatencyMs: z.number(),
});
export type DnsStats = z.infer<typeof dnsStatsSchema>;

export const dnsCacheSchema = z.object({
  total: z.number(),
  hitRate: z.number(),
  memoryBytes: z.number(),
  entries: z.array(
    z.object({ domain: z.string(), type: z.string(), answer: z.string(), ttl: z.number(), hits: z.number() }),
  ),
});
export type DnsCache = z.infer<typeof dnsCacheSchema>;

export const dnsLogStatusSchema = z.enum(["ok", "cached", "blocked", "fakeip", "error"]);
export type DnsLogStatus = z.infer<typeof dnsLogStatusSchema>;
export const dnsLogSchema = z.object({
  id: z.string(),
  time: z.number(),
  clientIp: z.string(),
  client: z.string().nullable(),
  domain: z.string(),
  qtype: z.string(),
  upstream: z.string(),
  durationMs: z.number(),
  answer: z.string(),
  status: dnsLogStatusSchema,
});
export type DnsLog = z.infer<typeof dnsLogSchema>;
