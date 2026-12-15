import { z } from "zod";
import { idSchema } from "./common";

export const groupTypeSchema = z.enum(["selector", "urltest", "fallback", "loadbalance"]);
export type GroupType = z.infer<typeof groupTypeSchema>;

export const GROUP_TYPE_LABEL: Record<GroupType, string> = {
  selector: "手动选择",
  urltest: "自动选择",
  fallback: "故障转移",
  loadbalance: "负载均衡",
};

export const groupInputSchema = z.object({
  tag: z
    .string()
    .min(1, "请输入组名")
    .max(32)
    .refine((v) => !["direct", "block"].includes(v), "不能使用保留名称"),
  type: groupTypeSchema,
  /** 成员：节点名或其它策略组 tag，按顺序 */
  members: z.array(z.string()),
  /** 按正则自动匹配节点名（为空则不启用） */
  filter: z.string(),
  excludeFilter: z.string().optional(),
  testUrl: z.string(),
  intervalSec: z.number().int().min(10).max(86400),
  toleranceMs: z.number().int().min(0).max(2000),
});
export type GroupInput = z.infer<typeof groupInputSchema>;

export const groupSchema = groupInputSchema.extend({
  id: idSchema,
  /** 当前选中（selector）或自动选出的成员 */
  selected: z.string().nullable(),
});
export type Group = z.infer<typeof groupSchema>;
export const groupListSchema = z.array(groupSchema);

export { AUTO_EXCLUDE, matchedNodes } from "@/lib/group-candidates";
