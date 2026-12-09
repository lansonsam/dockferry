import { z } from "zod";
import { proxyModeSchema } from "./common";
import { logLevelSchema } from "./monitor";

/* ---------- 概览 ---------- */
const egress = z.object({ ip: z.string(), country: z.string(), countryCode: z.string() });
/** 直连 / 代理出口各自独立查询：任一侧失败为 null（后端两侧都失败才报 502） */
export const egressSchema = z.object({ direct: egress.nullable(), proxy: egress.nullable() });
export type Egress = z.infer<typeof egressSchema>;

const gatewayOverviewSchema = z.object({
  core: z.object({ running: z.boolean(), version: z.string(), uptimeSec: z.number() }),
  mode: proxyModeSchema,
  containers: z.object({ proxied: z.number(), total: z.number(), running: z.number() }),
  trafficToday: z.object({ direct: z.number(), proxy: z.number() }),
  trafficMonth: z.object({ direct: z.number(), proxy: z.number() }),
  activeConnections: z.number(),
  dns: z.object({ queriesToday: z.number(), blockRate: z.number(), cacheHitRate: z.number() }),
  top: z.object({
    containers: z.array(z.object({ name: z.string(), bytes: z.number() })),
    domains: z.array(z.object({ domain: z.string(), count: z.number() })),
    nodes: z.array(z.object({ name: z.string(), bytes: z.number() })),
  }),
});
export type Overview = z.infer<typeof gatewayOverviewSchema>;
export const overviewSchema = z.union([
  z.object({
    panel: z.object({ version: z.string(), uptimeSec: z.number().nonnegative() }),
    /** 已接入的功能模块（网关概览就绪前逐个放开页面）；见 layout/nav.ts PATH_FEATURE */
    features: z.array(z.string()).optional(),
  }),
  gatewayOverviewSchema,
]);

/* ---------- 配置 / 草稿 ---------- */
export const pendingChangeSchema = z.object({
  id: z.string(),
  resource: z.string(),
  action: z.enum(["create", "update", "delete", "reorder"]),
  summary: z.string(),
  at: z.string(),
});
export type PendingChange = z.infer<typeof pendingChangeSchema>;
export const pendingSchema = z.object({
  changes: z.array(pendingChangeSchema),
  before: z.string(),
  after: z.string(),
});
export type Pending = z.infer<typeof pendingSchema>;

export const checkResultSchema = z.object({
  ok: z.boolean(),
  output: z.string(),
});
export const applyResultSchema = z.object({
  ok: z.boolean(),
  snapshotId: z.string().nullable(),
  check: checkResultSchema,
  durationMs: z.number(),
});
export type ApplyResult = z.infer<typeof applyResultSchema>;

export const currentConfigSchema = z.object({
  json: z.string(),
  generatedAt: z.string(),
  check: checkResultSchema,
});
export type CurrentConfig = z.infer<typeof currentConfigSchema>;

export const overrideSchema = z.object({
  enabled: z.boolean(),
  json: z.string(),
});
export type Override = z.infer<typeof overrideSchema>;

/* ---------- 快照 ---------- */
export const snapshotSchema = z.object({
  id: z.string(),
  createdAt: z.string(),
  reason: z.string(),
  sizeBytes: z.number(),
  changes: z.number(),
  auto: z.boolean(),
});
export type Snapshot = z.infer<typeof snapshotSchema>;
/** 整体备份文件（GET /export）：始终脱敏，节点凭据与订阅地址为空；tables / settings 内容前端不解析 */
export const backupFileSchema = z.looseObject({
  format: z.literal("dockferry-backup"),
  version: z.number().int(),
  schemaVersion: z.number().int(),
  dockferryVersion: z.string(),
  exportedAt: z.string(),
  redacted: z.boolean(),
  redactedFields: z.array(z.string()),
});
export type BackupFile = z.infer<typeof backupFileSchema>;
/** POST /import：导入为草稿；warnings 提示需要手动补填的凭据、被跳过的容器设置 */
export const importResultSchema = z.object({ ok: z.literal(true), revision: z.number(), warnings: z.array(z.string()) });
export type ImportResult = z.infer<typeof importResultSchema>;
export const snapshotDiffSchema = z.object({ before: z.string(), after: z.string() });

/* ---------- 内核 ---------- */
const coreEventSchema = z.object({ at: z.string(), event: z.string() });

/** sing-box 代理内核；M2 接入前后端返回 null */
export const singboxSchema = z.object({
  running: z.boolean(),
  version: z.string(),
  latestVersion: z.string(),
  channel: z.enum(["stable", "beta"]),
  uptimeSec: z.number(),
  pid: z.number().nullable(),
  memoryBytes: z.number(),
  goroutines: z.number(),
  geo: z.array(z.object({ name: z.string(), version: z.string(), updatedAt: z.string(), sizeBytes: z.number() })),
  history: z.array(coreEventSchema),
});
export type SingBox = z.infer<typeof singboxSchema>;

/** DockFerry 后端自身 */
export const backendSchema = z.object({
  version: z.string(),
  commit: z.string(),
  commitShort: z.string(),
  dirty: z.boolean(),
  commitTime: z.string(),
  buildTime: z.string(),
  goVersion: z.string(),
  platform: z.string(),
  pid: z.number(),
  startedAt: z.string(),
  uptimeSec: z.number(),
  memoryBytes: z.number(),
  goroutines: z.number(),
  database: z.object({
    driver: z.string(),
    ready: z.boolean(),
    /** ready 只表示已初始化并持有连接；healthy 表示刚才实际查询成功 */
    healthy: z.boolean(),
    error: z.string(),
    description: z.string(),
    serverVersion: z.string(),
    schemaVersion: z.number(),
    latestSchema: z.number(),
  }),
  history: z.array(coreEventSchema),
});
export type Backend = z.infer<typeof backendSchema>;

export const coreSchema = z.object({
  backend: backendSchema,
  singbox: singboxSchema.nullable(),
});
export type Core = z.infer<typeof coreSchema>;

/* ---------- 常规设置 ---------- */
export const settingsSchema = z.object({
  defaultMode: proxyModeSchema,
  mode: proxyModeSchema,
  mixedPort: z.number().int().min(1).max(65535),
  tproxyPort: z.number().int().min(1).max(65535),
  allowLan: z.boolean(),
  logLevel: logLevelSchema,
  sniff: z.boolean(),
  sniffOverrideDestination: z.boolean(),
  ipv6: z.boolean(),
  delayTestUrl: z.url("请输入有效地址"),
  delayTimeoutMs: z.number().int().min(500).max(30000),
  subscriptionDetour: z.string().min(1),
});
export type Settings = z.infer<typeof settingsSchema>;

/* ---------- 认证 / 安全 ---------- */
export const meSchema = z.object({ username: z.string(), mustChangePassword: z.boolean() });
export const sessionSchema = z.object({
  id: z.string(),
  ip: z.string(),
  userAgent: z.string(),
  createdAt: z.string(),
  lastSeen: z.string(),
  current: z.boolean(),
});
export type Session = z.infer<typeof sessionSchema>;
export const tokenSchema = z.object({
  id: z.string(),
  name: z.string(),
  prefix: z.string(),
  createdAt: z.string(),
  lastUsed: z.string().nullable(),
  scope: z.enum(["read", "write"]),
});
export type ApiToken = z.infer<typeof tokenSchema>;
export const tokenCreatedSchema = tokenSchema.extend({ secret: z.string() });
export const accessControlSchema = z.object({
  enabled: z.boolean(),
  cidrs: z.array(z.string()),
  loginRateLimit: z.number().int().min(1).max(100),
});
export type AccessControl = z.infer<typeof accessControlSchema>;

export const passwordChangeSchema = z
  .object({
    current: z.string().min(1, "请输入当前密码"),
    next: z.string().min(8, "新密码至少 8 位"),
    confirm: z.string(),
  })
  .refine((v) => v.next === v.confirm, { path: ["confirm"], message: "两次输入不一致" });
export type PasswordChange = z.infer<typeof passwordChangeSchema>;
