import { z } from "zod";
import { okSchema, type ProxyMode } from "@/schemas/common";
import { trafficHistorySchema, trafficLiveSchema, type TrafficGroupBy, type TrafficRange } from "@/schemas/monitor";
import {
  accessControlSchema,
  applyResultSchema,
  backupFileSchema,
  checkResultSchema,
  coreSchema,
  currentConfigSchema,
  egressSchema,
  importResultSchema,
  meSchema,
  overrideSchema,
  overviewSchema,
  pendingSchema,
  sessionSchema,
  settingsSchema,
  snapshotDiffSchema,
  snapshotSchema,
  tokenCreatedSchema,
  tokenSchema,
  type AccessControl,
  type Override,
  type Settings,
} from "@/schemas/system";
import { API_BASE, USE_MOCK, qs, request } from "./client";

export const overviewApi = {
  get: () => request(overviewSchema, "GET", "/overview"),
  egress: () => request(egressSchema, "GET", "/egress-ip"),
  setMode: (mode: ProxyMode) => request(settingsSchema, "PATCH", "/settings", { mode }),
};

export const connectionsApi = {
  close: (id: string) => request(okSchema, "DELETE", `/connections/${id}`),
  /** 省略 ids = 断开全部；ids 为空数组不断开任何连接 */
  closeMany: (ids?: string[]) =>
    request(z.object({ closed: z.number() }), "DELETE", "/connections", ids ? { ids } : undefined),
};

export const trafficApi = {
  live: (window = 60) => request(trafficLiveSchema, "GET", `/traffic/live${qs({ window })}`),
  history: (range: TrafficRange, groupBy: TrafficGroupBy) =>
    request(trafficHistorySchema, "GET", `/traffic/history${qs({ range, groupBy })}`),
};

export const configApi = {
  pending: () => request(pendingSchema, "GET", "/config/pending"),
  apply: () => request(applyResultSchema, "POST", "/config/apply"),
  discard: () => request(okSchema, "DELETE", "/config/pending"),
  current: () => request(currentConfigSchema, "GET", "/config/current"),
  getOverride: () => request(overrideSchema, "GET", "/config/override"),
  setOverride: (o: Override) => request(overrideSchema, "PUT", "/config/override", o),
  check: (json: string) => request(checkResultSchema, "POST", "/config/check", { json }),
};

export const snapshotsApi = {
  list: () => request(z.array(snapshotSchema), "GET", "/snapshots"),
  diff: (id: string) => request(snapshotDiffSchema, "GET", `/snapshots/${id}/diff`),
  restore: (id: string) => request(okSchema, "POST", `/snapshots/${id}/restore`),
  create: (reason: string) => request(snapshotSchema, "POST", "/snapshots", { reason }),
  remove: (id: string) => request(okSchema, "DELETE", `/snapshots/${id}`),
  exportAll: () => request(backupFileSchema, "GET", "/export"),
  importAll: (data: unknown) => request(importResultSchema, "POST", "/import", data),
};

export const coreApi = {
  get: () => request(coreSchema, "GET", "/core"),
  restart: () => request(okSchema, "POST", "/core/restart"),
  upgrade: () => request(coreSchema, "POST", "/core/upgrade"),
  geoUpdate: () => request(coreSchema, "POST", "/core/geo-update"),
};

export const settingsApi = {
  get: () => request(settingsSchema, "GET", "/settings"),
  update: (patch: Partial<Settings>) => request(settingsSchema, "PATCH", "/settings", patch),
};

export const authApi = {
  me: () => request(meSchema, "GET", "/auth/me"),
  sessions: () => request(z.array(sessionSchema), "GET", "/auth/sessions"),
  kick: (id: string) => request(okSchema, "DELETE", `/auth/sessions/${id}`),
  changePassword: (current: string, next: string) =>
    request(okSchema, "POST", "/auth/password", { current, next }),
  tokens: () => request(z.array(tokenSchema), "GET", "/auth/tokens"),
  createToken: (name: string, scope: "read" | "write") =>
    request(tokenCreatedSchema, "POST", "/auth/tokens", { name, scope }),
  revokeToken: (id: string) => request(okSchema, "DELETE", `/auth/tokens/${id}`),
  access: () => request(accessControlSchema, "GET", "/auth/access"),
  setAccess: (a: AccessControl) => request(accessControlSchema, "PUT", "/auth/access", a),
};

/** 登录/登出：mock 模式走 Next route handler（设置 httpOnly cookie），否则走后端 */
const authBase = USE_MOCK ? "/api/mock/auth" : `${API_BASE}/auth`;

export async function login(password: string): Promise<void> {
  const res = await fetch(`${authBase}/login`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ password }),
  });
  if (!res.ok) {
    const data = (await res.json().catch(() => null)) as { error?: { message?: string } } | null;
    throw new Error(data?.error?.message ?? "登录失败");
  }
}

export async function logout(): Promise<void> {
  const res = await fetch(`${authBase}/logout`, { method: "POST" });
  if (!res.ok) throw new Error("退出登录失败，请重试");
}
