import { z } from "zod";
import { okSchema } from "@/schemas/common";
import {
  delayResultSchema,
  nodeImportResultSchema,
  nodeSchema,
  type NodeInput,
  type NodePatch,
} from "@/schemas/node";
import { subscriptionSchema, type SubscriptionInput } from "@/schemas/subscription";
import { groupSchema, type GroupInput } from "@/schemas/group";
import { ruleSchema, ruleTestResultSchema, type RuleInput } from "@/schemas/rule";
import { rulesetRefreshSchema, rulesetSchema, type RulesetInput } from "@/schemas/ruleset";
import { request } from "./client";
import { crudResource } from "./resource";

const delayBatchSize = 8;

export const nodesApi = {
  ...crudResource<typeof nodeSchema, NodeInput>("/nodes", nodeSchema),
  update: (id: string, patch: NodePatch) => request(nodeSchema, "PATCH", `/nodes/${id}`, patch),
  import: (text: string, subscriptionId?: string) =>
    request(nodeImportResultSchema, "POST", "/nodes/import", { text, subscriptionId }),
  delay: async (ids: string[], onBatch?: (rows: z.output<typeof delayResultSchema>) => void) => {
    const results: z.output<typeof delayResultSchema> = [];
    for (let offset = 0; offset < ids.length; offset += delayBatchSize) {
      const batch = ids.slice(offset, offset + delayBatchSize);
      const rows = await request(delayResultSchema, "POST", "/nodes/delay", { ids: batch });
      if (rows.length !== batch.length || new Set(rows.map((r) => r.id)).size !== batch.length || rows.some((r) => !batch.includes(r.id))) {
        throw new Error("测速结果不完整，请重试");
      }
      results.push(...rows);
      // 跳过项保留在结果中，供进度组件移出队列，不能作为超时样本。
      onBatch?.(rows);
    }
    return results;
  },
  shareLinks: (ids: string[]) => request(z.array(z.string()), "POST", "/nodes/export", { ids }),
};

export const subscriptionsApi = {
  ...crudResource<typeof subscriptionSchema, SubscriptionInput>("/subscriptions", subscriptionSchema),
  refresh: (id: string) => request(subscriptionSchema, "POST", `/subscriptions/${id}/refresh`),
};

export const groupsApi = {
  ...crudResource<typeof groupSchema, GroupInput>("/groups", groupSchema),
  /** selector 立即生效，不走草稿 */
  select: (id: string, member: string) => request(groupSchema, "PUT", `/groups/${id}/selected`, { member }),
  reorder: (ids: string[]) => request(okSchema, "PUT", "/groups/order", { ids }),
  test: (id: string) => request(delayResultSchema, "POST", `/groups/${id}/delay`),
};

export const rulesApi = {
  ...crudResource<typeof ruleSchema, RuleInput>("/rules", ruleSchema),
  reorder: (ids: string[]) => request(okSchema, "PUT", "/rules/order", { ids }),
  test: (input: string, sourceIp?: string) =>
    request(ruleTestResultSchema, "POST", "/rules/test", { input, sourceIp }),
};

export const rulesetsApi = {
  ...crudResource<typeof rulesetSchema, RulesetInput>("/rulesets", rulesetSchema),
  refresh: (id: string) => request(rulesetRefreshSchema, "POST", `/rulesets/${id}/refresh`),
};
