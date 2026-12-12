import { NextResponse, type NextRequest } from "next/server";
import { SESSION_COOKIE } from "@/lib/session";

/**
 * 1. 后端未初始化：除 /setup 外的页面都跳转到 /setup。
 * 2. 已初始化：/setup 只允许已登录用户带 ?rerun=1 进入（“重新运行初始化向导”），否则回仪表盘。
 * 3. 没有会话 Cookie：跳转 /login（只是乐观检查，真正的鉴权在 dockferry-core）。
 */

async function backendFetch(url: string | URL, headers?: HeadersInit) {
  return fetch(url, { headers, cache: "no-store", signal: AbortSignal.timeout(2000) }).catch(() => null);
}

async function setupStatus(request: NextRequest, mock: boolean, core?: string) {
  const url = mock ? new URL("/api/mock/setup/status", request.url) : core ? `${core}/api/v1/setup/status` : null;
  if (!url) return null;
  const res = await backendFetch(url);
  const status = res?.ok ? await res.json().catch(() => null) : null;
  if (typeof status?.initialized !== "boolean") return null;
  const features = Array.isArray(status.features)
    ? status.features.filter((name: unknown) => typeof name === "string" && /^[a-z0-9_-]+$/.test(name))
    : [];
  return { initialized: Boolean(status.initialized), features: features.join(",") };
}

export async function proxy(request: NextRequest) {
  const { pathname, search, searchParams } = request.nextUrl;
  const mock = process.env.NEXT_PUBLIC_USE_MOCK === "1";
  const core = process.env.GATEWAY_CORE_URL?.replace(/\/+$/, "");
  const cookie = request.cookies.get(SESSION_COOKIE)?.value;
  const status = await setupStatus(request, mock, core);
  const initialized = status?.initialized ?? null;

  if (initialized === false) {
    if (pathname === "/setup") return NextResponse.next();
    return NextResponse.redirect(new URL("/setup", request.url));
  }

  // 过期、被撤销或重启前签发的 Cookie 不能把用户从登录页重定向回受保护页面。
  let hasSession = mock ? cookie?.startsWith("mock-") === true : Boolean(cookie);
  if (!mock && core && cookie && (pathname === "/login" || pathname === "/setup")) {
    const res = await backendFetch(`${core}/api/v1/auth/me`, { cookie: `${SESSION_COOKIE}=${encodeURIComponent(cookie)}` });
    hasSession = res?.ok === true;
  }

  if (pathname === "/setup") {
    if (initialized === null || (hasSession && searchParams.get("rerun") === "1")) return NextResponse.next();
    return NextResponse.redirect(new URL(hasSession ? "/" : "/login", request.url));
  }

  if (pathname === "/login") {
    if (hasSession) return NextResponse.redirect(new URL("/", request.url));
    return NextResponse.next();
  }
  if (!hasSession) {
    const url = new URL("/login", request.url);
    if (pathname !== "/") url.searchParams.set("next", pathname + search);
    return NextResponse.redirect(url);
  }
  // 复用本次状态查询，覆盖客户端同名头。仅作导航提示，鉴权仍由 Go 执行。
  const headers = new Headers(request.headers);
  headers.set("x-dockferry-features", status?.features ?? "");
  return NextResponse.next({ request: { headers } });
}

export const config = {
  // 跳过 API、WebSocket、静态资源
  matcher: ["/((?!api|ws|_next/static|_next/image|monaco|favicon.ico|icon.svg|.*\\.(?:svg|png|jpg|ico|webp|txt|js|css|map|woff2)$).*)"],
};
