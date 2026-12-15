import { z } from "zod";
import { idSchema } from "./common";

export const containerStateSchema = z.enum(["running", "exited", "restarting", "paused", "created"]);
export type ContainerState = z.infer<typeof containerStateSchema>;

export const containerSchema = z.object({
  id: idSchema,
  name: z.string(),
  image: z.string(),
  state: containerStateSchema,
  status: z.string(),
  composeProject: z.string().nullable(),
  /** proxy = 是否为 DockFerry 代理网络 */
  networks: z.array(z.object({ name: z.string(), ip: z.string(), proxy: z.boolean() })),
  ports: z.array(z.string()),
  labels: z.record(z.string(), z.string()),
  createdAt: z.string(),
  /** 是否已加入代理网络 */
  proxied: z.boolean(),
  /** "rule" = 跟随路由规则；也可以是策略组 tag 或 "direct" */
  outbound: z.string(),
  upSpeed: z.number(),
  downSpeed: z.number(),
});
export type Container = z.infer<typeof containerSchema>;
export const containerListSchema = z.array(containerSchema);

export const containerDetailSchema = containerSchema.extend({
  /** Docker HostConfig.Dns，空数组表示默认。旧版 core 未返回时保持未知。 */
  configuredDns: z.array(z.string()).optional(),
  traffic24h: z.array(z.object({ t: z.string(), up: z.number(), down: z.number() })),
  recentDns: z.array(
    z.object({ time: z.string(), domain: z.string(), qtype: z.string(), status: z.string(), answer: z.string() }),
  ),
  connections: z.array(
    z.object({ id: z.string(), host: z.string(), rule: z.string(), chain: z.string(), up: z.number(), down: z.number() }),
  ),
  env: z.array(z.string()),
});
export type ContainerDetail = z.infer<typeof containerDetailSchema>;

export const containerProxyInputSchema = z.object({
  enabled: z.boolean(),
  outbound: z.string(),
});
export type ContainerProxyInput = z.infer<typeof containerProxyInputSchema>;

export const dnsInjectResultSchema = z.object({
  id: idSchema,
});
export type DnsInjectResult = z.infer<typeof dnsInjectResultSchema>;

export const networkSchema = z.object({
  name: z.string(),
  status: z.enum(["ok", "missing", "drift"]),
  driver: z.enum(["bridge", "macvlan"]),
  subnet: z.string(),
  gateway: z.string(),
  gwPriority: z.number(),
  ipv6: z.boolean(),
  drift: z.array(z.string()),
  nftables: z.array(z.object({ name: z.string(), ok: z.boolean(), detail: z.string() })),
  members: z.number(),
  checkedAt: z.string(),
});
export type Network = z.infer<typeof networkSchema>;

export const networkInputSchema = z.object({
  driver: z.enum(["bridge", "macvlan"]),
  subnet: z
    .string()
    .regex(/^\d{1,3}(\.\d{1,3}){3}\/\d{1,2}$/, "子网格式如 172.30.0.0/24"),
  gateway: z.string().regex(/^\d{1,3}(\.\d{1,3}){3}$/, "网关格式如 172.30.0.1"),
  gwPriority: z.number().int().min(1).max(1000),
  ipv6: z.boolean(),
});
export type NetworkInput = z.infer<typeof networkInputSchema>;

export const autoJoinSchema = z.object({
  enabled: z.boolean(),
  labelSelector: z.string(),
  nameRegex: z.string(),
  defaultOutbound: z.string(),
  restartOnJoin: z.boolean(),
});
export type AutoJoin = z.infer<typeof autoJoinSchema>;
