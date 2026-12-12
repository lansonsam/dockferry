import { z } from "zod";
import { idSchema, outboundTag } from "./common";

export const RULE_TYPES = [
  "domain",
  "domain_suffix",
  "domain_keyword",
  "domain_regex",
  "geosite",
  "geoip",
  "ip_cidr",
  "source_ip_cidr",
  "port",
  "rule_set",
  "logical",
] as const;
export const ruleTypeSchema = z.enum(RULE_TYPES);
export type RuleType = z.infer<typeof ruleTypeSchema>;
export type MatchType = Exclude<RuleType, "logical">;

export const RULE_TYPE_LABEL: Record<RuleType, string> = {
  domain: "完整域名",
  domain_suffix: "域名后缀",
  domain_keyword: "域名关键字",
  domain_regex: "域名正则",
  geosite: "GeoSite",
  geoip: "GeoIP",
  ip_cidr: "IP 段",
  source_ip_cidr: "来源（容器）",
  port: "端口",
  rule_set: "规则集",
  logical: "逻辑组合",
};

export const conditionSchema = z.object({
  type: ruleTypeSchema.exclude(["logical"]),
  values: z.array(z.string().min(1)).min(1, "至少一个值"),
});
export type Condition = z.infer<typeof conditionSchema>;

export const ruleInputSchema = z
  .object({
    type: ruleTypeSchema,
    values: z.array(z.string()),
    logicalMode: z.enum(["and", "or"]),
    conditions: z.array(conditionSchema),
    invert: z.boolean(),
    outbound: outboundTag,
    note: z.string().max(80),
    enabled: z.boolean(),
  })
  .superRefine((v, ctx) => {
    if (v.type === "logical") {
      if (v.conditions.length < 2)
        ctx.addIssue({ code: "custom", path: ["conditions"], message: "逻辑组合至少需要两个条件" });
    } else if (v.values.length === 0) {
      ctx.addIssue({ code: "custom", path: ["values"], message: "至少填写一个匹配值" });
    }
  });
export type RuleInput = z.infer<typeof ruleInputSchema>;

export const ruleSchema = z.object({
  id: idSchema,
  type: ruleTypeSchema,
  values: z.array(z.string()),
  logicalMode: z.enum(["and", "or"]),
  conditions: z.array(conditionSchema),
  invert: z.boolean(),
  outbound: z.string(),
  note: z.string(),
  enabled: z.boolean(),
  hits: z.number(),
});
export type Rule = z.infer<typeof ruleSchema>;
export const ruleListSchema = z.array(ruleSchema);

export const ruleTestResultSchema = z.object({
  input: z.string(),
  resolvedIp: z.string().nullable(),
  matched: ruleSchema.nullable(),
  index: z.number().nullable(),
  outbound: z.string(),
  chain: z.array(z.string()),
  trace: z.array(z.object({ ruleId: z.string(), index: z.number(), matched: z.boolean(), reason: z.string() })),
  inconclusive: z.boolean(),
});
export type RuleTestResult = z.infer<typeof ruleTestResultSchema>;
