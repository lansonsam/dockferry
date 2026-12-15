import type { z } from "zod";

export const USE_MOCK = process.env.NEXT_PUBLIC_USE_MOCK === "1";
export const API_BASE = "/api/v1";

/** 后端错误码 → 中文提示 */
const ERROR_MESSAGES: Record<string, string> = {
  UNAUTHORIZED: "登录已过期，请重新登录",
  INVALID_PASSWORD: "密码错误",
  RATE_LIMITED: "尝试次数过多，请稍后再试",
  NOT_FOUND: "资源不存在",
  CONFLICT: "名称已存在",
  VALIDATION_FAILED: "参数校验失败",
  CONFIG_CHECK_FAILED: "sing-box 配置校验失败",
  NOTHING_TO_APPLY: "没有待应用的改动",
  CORE_UNAVAILABLE: "内核未运行",
  DOCKER_UNAVAILABLE: "无法连接 Docker",
  NETWORK_MISSING: "代理网络 dockferry-net 不存在",
  IMPORT_FAILED: "导入失败",
  RESPONSE_INVALID: "后端返回的数据格式与前端不一致",
};

export class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
    public details?: unknown,
  ) {
    super(ERROR_MESSAGES[code] ? `${ERROR_MESSAGES[code]}${message && message !== code ? `：${message}` : ""}` : message);
    this.name = "ApiError";
  }
}

export type Method = "GET" | "POST" | "PUT" | "PATCH" | "DELETE";

async function callMock(method: Method, path: string, body?: unknown): Promise<unknown> {
  const { handleMock } = await import("@/mocks/handlers");
  return handleMock(method, path, body);
}

async function callHttp(method: Method, path: string, body?: unknown, signal?: AbortSignal): Promise<unknown> {
  const res = await fetch(`${API_BASE}${path}`, {
    method,
    credentials: "same-origin",
    signal,
    headers: body === undefined ? undefined : { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  let data: unknown = null;
  try {
    if (text) data = JSON.parse(text);
  } catch {
    if (res.ok) throw new ApiError(502, "RESPONSE_INVALID", "后端没有返回 JSON");
  }
  if (!res.ok) {
    const err = (data as { error?: { code?: string; message?: string; details?: unknown } } | null)?.error;
    if (res.status === 401 && typeof window !== "undefined" && !path.startsWith("/auth/") && !path.startsWith("/setup/")) {
      window.location.href = `/login?next=${encodeURIComponent(window.location.pathname + window.location.search)}`;
    }
    throw new ApiError(res.status, err?.code ?? `HTTP_${res.status}`, err?.message ?? res.statusText, err?.details);
  }
  return data;
}

/** 类型化请求：响应一律经过 Zod 解析 */
export async function request<S extends z.ZodType>(
  schema: S,
  method: Method,
  path: string,
  body?: unknown,
  signal?: AbortSignal,
): Promise<z.output<S>> {
  const raw = USE_MOCK ? await callMock(method, path, body) : await callHttp(method, path, body, signal);
  const parsed = schema.safeParse(raw);
  if (!parsed.success) {
    console.error(`[api] ${method} ${path} 响应校验失败`, parsed.error.issues);
    throw new ApiError(500, "RESPONSE_INVALID", parsed.error.issues[0]?.message ?? "");
  }
  return parsed.data;
}

export const qs = (params: Record<string, string | number | boolean | undefined | null>) => {
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) if (v !== undefined && v !== null && v !== "") sp.set(k, String(v));
  const s = sp.toString();
  return s ? `?${s}` : "";
};
