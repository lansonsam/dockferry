import { z } from "zod";

export const setupStatusSchema = z.object({
  initialized: z.boolean(),
  hasPassword: z.boolean(),
  version: z.string(),
  panelOnly: z.boolean().optional(),
  features: z.array(z.string()).optional(),
  /** 数据库选择：locked 表示已由环境变量 DOCKFERRY_DB_* 固定，向导里不能改 */
  database: z
    .object({
      driver: z.string(),
      locked: z.boolean(),
      ready: z.boolean(),
      options: z.array(z.enum(["sqlite", "postgres"])).optional(),
    })
    .optional(),
});
export type DatabaseChoice = { driver: "sqlite" | "postgres"; dsn: string };
export type SetupStatus = z.infer<typeof setupStatusSchema>;

export const checkStatusSchema = z.enum(["pass", "warn", "fail"]);
export type CheckStatus = z.infer<typeof checkStatusSchema>;

export const envCheckSchema = z.object({
  id: z.string(),
  name: z.string(),
  status: checkStatusSchema,
  detail: z.string(),
  /** 失败 / 警告时的修复提示（可包含命令） */
  fix: z.string().nullable(),
});
export type EnvCheck = z.infer<typeof envCheckSchema>;
export const envCheckListSchema = z.array(envCheckSchema);

export const setupPasswordSchema = z
  .object({
    password: z.string().min(8, "至少 8 位"),
    confirm: z.string(),
  })
  .refine((v) => v.password === v.confirm, { path: ["confirm"], message: "两次输入不一致" });
export type SetupPassword = z.infer<typeof setupPasswordSchema>;

export const setupNetworkSchema = z.object({
  name: z
    .string()
    .min(1, "请输入网络名")
    .regex(/^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/, "只能包含字母、数字、. _ -"),
  subnet: z.string().regex(/^\d{1,3}(\.\d{1,3}){3}\/\d{1,2}$/, "格式如 172.30.0.0/24"),
  gateway: z.string().regex(/^\d{1,3}(\.\d{1,3}){3}$/, "格式如 172.30.0.1"),
});
export type SetupNetwork = z.infer<typeof setupNetworkSchema>;

export const dnsPresetSchema = z.enum(["domestic_first", "foreign_first"]);
export type DnsPreset = z.infer<typeof dnsPresetSchema>;

export const setupCompleteSchema = z.object({
  /** 重新运行向导时可留空，表示保持当前密码 */
  password: z.string().nullable(),
  network: setupNetworkSchema,
  subscription: z.object({ name: z.string(), url: z.string() }).nullable(),
  nodeLinks: z.string().nullable(),
  dns: z.object({ preset: dnsPresetSchema, adblock: z.boolean(), fakeip: z.boolean() }),
  containers: z.array(z.string()),
});
export type SetupComplete = z.infer<typeof setupCompleteSchema>;

export const setupResultSchema = z.object({
  ok: z.boolean(),
  nodesAdded: z.number(),
  containersJoined: z.number(),
  snapshotId: z.string().nullable(),
});
export type SetupResult = z.infer<typeof setupResultSchema>;
