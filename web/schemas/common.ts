import { z } from "zod";

export const idSchema = z.string().min(1);
/** 出站标签：策略组 tag / "direct" / "block" */
export const outboundTag = z.string().min(1, "请选择出站");

export const okSchema = z.object({ ok: z.literal(true) });
export type Ok = z.infer<typeof okSchema>;

export const proxyModeSchema = z.enum(["rule", "global", "direct"]);
export type ProxyMode = z.infer<typeof proxyModeSchema>;

export const PROXY_MODE_LABEL: Record<ProxyMode, string> = {
  rule: "规则",
  global: "全局",
  direct: "直连",
};

/** 多行文本 → 字符串数组 */
export const linesToArray = (s: string) =>
  s
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter(Boolean);
