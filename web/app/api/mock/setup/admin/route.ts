import { NextResponse, type NextRequest } from "next/server";
import { isMockMode, mockServerState } from "@/lib/mock-server-state";

/** 仅 mock 模式：只保存密码，保留向导独占凭证 */
export async function POST(request: NextRequest) {
  if (!isMockMode()) return NextResponse.json({ error: { code: "NOT_FOUND", message: "mock 未启用" } }, { status: 404 });
  const body = (await request.json().catch(() => ({}))) as { password?: string };
  const s = mockServerState();
  if (s.initialized) return NextResponse.json({ error: { code: "ALREADY_INITIALIZED", message: "已完成初始化" } }, { status: 409 });
  const active = s.lease && s.lease.expires > Date.now() ? s.lease : undefined;
  if (active && request.cookies.get("dockferry_setup")?.value !== active.token) {
    return NextResponse.json({ error: { code: "SETUP_IN_PROGRESS", message: "当前正在初始化，禁止访问" } }, { status: 423 });
  }
  if (!active && !s.password) return NextResponse.json({ error: { code: "SETUP_TOKEN_REQUIRED", message: "请刷新向导" } }, { status: 403 });
  if (!body.password || body.password.length < 8 || (s.password && s.password !== body.password)) {
    return NextResponse.json({ error: { code: "INVALID_PASSWORD", message: "密码无效" } }, { status: 401 });
  }
  s.password = body.password;
  s.lease = { token: crypto.randomUUID(), expires: Date.now() + 900_000 };
  const res = NextResponse.json({ ok: true, initialized: false });
  res.cookies.set("dockferry_setup", s.lease.token, { path: "/api/mock/setup", httpOnly: true, sameSite: "strict", maxAge: 900, secure: request.nextUrl.protocol === "https:" });
  return res;
}
