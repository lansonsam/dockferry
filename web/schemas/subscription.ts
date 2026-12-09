import { z } from "zod";
import { idSchema } from "./common";

export const subscriptionInputSchema = z.object({
  name: z.string().min(1, "请输入名称").max(40),
  url: z.url("请输入有效的订阅地址"),
  enabled: z.boolean(),
  /** 自动更新间隔（小时），0 = 不自动更新 */
  autoUpdateHours: z.number().int().min(0).max(720),
  include: z.string(),
  exclude: z.string(),
  /** 每行一条：`正则=>替换` */
  renameRules: z.string(),
});
export type SubscriptionInput = z.infer<typeof subscriptionInputSchema>;

export const subscriptionSchema = subscriptionInputSchema.extend({
  id: idSchema,
  nodeCount: z.number(),
  lastUpdated: z.string().nullable(),
  /** 解析自 subscription-userinfo */
  usage: z
    .object({
      upload: z.number(),
      download: z.number(),
      total: z.number(),
      expire: z.string().nullable(),
    })
    .nullable(),
  history: z.array(
    z.object({
      at: z.string(),
      ok: z.boolean(),
      nodeCount: z.number(),
      message: z.string(),
    }),
  ),
});
export type Subscription = z.infer<typeof subscriptionSchema>;
export const subscriptionListSchema = z.array(subscriptionSchema);
