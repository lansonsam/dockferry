import { z } from "zod";
import { idSchema } from "./common";

export const rulesetInputSchema = z.object({
  tag: z
    .string()
    .min(1, "请输入标签")
    .max(48)
    .regex(/^[a-z0-9._!-]+$/i, "只能包含字母、数字、点、下划线、! 和连字符"),
  url: z.url("请输入有效地址"),
  format: z.enum(["binary", "source"]),
  updateIntervalHours: z.number().int().min(1).max(720),
  detour: z.string(),
});
export type RulesetInput = z.infer<typeof rulesetInputSchema>;

/**
 * 内核校验说明：binary 格式经 sing-box rule-set decompile 完整校验（validation: "kernel"），
 * source 只有 JSON 结构检查（validation: "structure_only"）。代理出站绑定到指定的 sing-box 出站。
 */

export const rulesetSchema = rulesetInputSchema.extend({
  id: idSchema,
  entries: z.number(),
  lastUpdated: z.string().nullable(),
  builtin: z.boolean(),
  usedBy: z.number(),
});
export type Ruleset = z.infer<typeof rulesetSchema>;
export const rulesetListSchema = z.array(rulesetSchema);
export const rulesetRefreshSchema = rulesetSchema.extend({ validation: z.enum(["structure_only", "kernel"]) });

// 走 jsdelivr 镜像（同一份 GitHub rule-set 分支）：国内直连 raw.githubusercontent.com 基本不通，
// jsdelivr 国内外都能直连，规则集默认直连下载时不依赖节点可用。
const SAGER = "https://cdn.jsdelivr.net/gh/SagerNet/sing-geosite@rule-set";
const SAGER_IP = "https://cdn.jsdelivr.net/gh/SagerNet/sing-geoip@rule-set";
/** 内置常用规则集（一键添加） */
export const BUILTIN_RULESETS: { tag: string; url: string; desc: string }[] = [
  { tag: "geosite-cn", url: `${SAGER}/geosite-cn.srs`, desc: "中国大陆常见域名" },
  { tag: "geosite-geolocation-!cn", url: `${SAGER}/geosite-geolocation-!cn.srs`, desc: "非中国大陆域名" },
  { tag: "geoip-cn", url: `${SAGER_IP}/geoip-cn.srs`, desc: "中国大陆 IP 段" },
  { tag: "geosite-category-ads-all", url: `${SAGER}/geosite-category-ads-all.srs`, desc: "广告与追踪" },
  { tag: "geosite-openai", url: `${SAGER}/geosite-openai.srs`, desc: "OpenAI / ChatGPT" },
  { tag: "geosite-netflix", url: `${SAGER}/geosite-netflix.srs`, desc: "Netflix" },
  { tag: "geosite-youtube", url: `${SAGER}/geosite-youtube.srs`, desc: "YouTube" },
  { tag: "geosite-telegram", url: `${SAGER}/geosite-telegram.srs`, desc: "Telegram" },
  { tag: "geosite-github", url: `${SAGER}/geosite-github.srs`, desc: "GitHub" },
  { tag: "geosite-apple-cn", url: `${SAGER}/geosite-apple-cn.srs`, desc: "Apple 中国大陆 CDN" },
  { tag: "geosite-private", url: `${SAGER}/geosite-private.srs`, desc: "局域网 / 私有域名" },
];
