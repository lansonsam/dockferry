import { z } from "zod";

/** /ws/traffic 推送帧：携带服务端毫秒时间戳 t（客户端按它去重合并，不信任本地到达时间）。 */
export const trafficTickSchema = z.object({ t: z.number(), up: z.number(), down: z.number() });
export type TrafficTick = z.infer<typeof trafficTickSchema>;

export const trafficLivePointSchema = z.object({ t: z.number(), up: z.number(), down: z.number() });
export const trafficLiveSchema = z.object({ points: z.array(trafficLivePointSchema) });
export type TrafficLivePoint = z.infer<typeof trafficLivePointSchema>;

export const connectionSchema = z.object({
  id: z.string(),
  start: z.number(),
  network: z.enum(["tcp", "udp"]),
  sourceIp: z.string(),
  source: z.string().nullable(),
  host: z.string(),
  destIp: z.string(),
  destPort: z.number(),
  rule: z.string(),
  chain: z.array(z.string()),
  upload: z.number(),
  download: z.number(),
  upSpeed: z.number(),
  downSpeed: z.number(),
});
export type Connection = z.infer<typeof connectionSchema>;
export const connectionsSnapshotSchema = z.object({
  connections: z.array(connectionSchema),
  uploadTotal: z.number(),
  downloadTotal: z.number(),
});
export type ConnectionsSnapshot = z.infer<typeof connectionsSnapshotSchema>;

export const KNOWN_LOG_SOURCES = ["sing-box", "core", "access", "gateway", "dns"] as const;
export type KnownLogSource = (typeof KNOWN_LOG_SOURCES)[number];
export const logLevelSchema = z.enum(["debug", "info", "warn", "error"]);
export type LogLevel = z.infer<typeof logLevelSchema>;
export const logLineSchema = z.object({
  id: z.string(),
  time: z.number(),
  level: logLevelSchema,
  source: z.string().min(1),
  message: z.string(),
});
export type LogLine = z.infer<typeof logLineSchema>;

export const trafficRangeSchema = z.enum(["24h", "7d", "30d", "12m"]);
export type TrafficRange = z.infer<typeof trafficRangeSchema>;
export const trafficGroupBySchema = z.enum(["container", "node", "outbound"]);
export type TrafficGroupBy = z.infer<typeof trafficGroupBySchema>;

export const trafficHistorySchema = z.object({
  range: trafficRangeSchema,
  groupBy: trafficGroupBySchema,
  keys: z.array(z.string()),
  buckets: z.array(z.object({ t: z.string() }).catchall(z.number())),
  totals: z.array(z.object({ key: z.string(), up: z.number(), down: z.number() })),
});
export type TrafficHistory = z.infer<typeof trafficHistorySchema>;

/** /ws/events 的系统事件主题（与 internal/eventbus 一致；session.revoked 不推送） */
export const systemEventTopicSchema = z.enum([
  "config.draft.changed",
  "config.applied",
  "config.apply.failed",
  "subscription.refreshed",
  "ruleset.refreshed",
  "container.changed",
  "core.state.changed",
]);
export type SystemEventTopic = z.infer<typeof systemEventTopicSchema>;
/** /ws/events：每条消息一个事件，只推送连上之后真实发生的事件 */
export const systemEventSchema = z.object({
  topic: systemEventTopicSchema,
  time: z.number(),
  payload: z.record(z.string(), z.unknown()).optional(),
});
export type SystemEvent = z.infer<typeof systemEventSchema>;
