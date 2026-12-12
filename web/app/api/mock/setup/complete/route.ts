import { NextResponse, type NextRequest } from "next/server";
import { setMockSession } from "@/lib/session";
import { isMockMode, mockServerState } from "@/lib/mock-server-state";

/** 仅 mock 模式：标记已初始化、记住新密码，并直接登录 */
export async function POST(request: NextRequest) {
  if (!isMockMode()) return NextResponse.json({ error: { code: "NOT_FOUND", message: "mock 未启用" } }, { status: 404 });
  const body = (await request.json().catch(() => ({}))) as { password?: string };
  const s = mockServerState();
  if (s.initialized) return NextResponse.json({ error: { code: "ALREADY_INITIALIZED", message: "已完成初始化" } }, { status: 409 });
  if (!s.lease || s.lease.expires <= Date.now()) {
    return NextResponse.json({ error: { code: "SETUP_TOKEN_REQUIRED", message: "初始化凭证缺失或已过期，请刷新页面重新开始" } }, { status: 403 });
  }
  if (request.cookies.get("dockferry_setup")?.value !== s.lease.token) {
    return NextResponse.json({ error: { code: "SETUP_IN_PROGRESS", message: "当前正在初始化，禁止访问" } }, { status: 423 });
  }
  if (body.password) s.password = body.password;
  if (!s.password) {
    return NextResponse.json({ error: { code: "VALIDATION_FAILED", message: "首次初始化必须设置管理员密码" } }, { status: 400 });
  }
  s.initialized = true;
  const res = NextResponse.json({ ok: true });
  delete s.lease;
  res.cookies.set("dockferry_setup", "", { path: "/api/mock/setup", maxAge: 0 });
  setMockSession(res, request);
  return res;
}
