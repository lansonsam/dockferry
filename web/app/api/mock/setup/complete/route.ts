import { NextResponse, type NextRequest } from "next/server";
import { setMockSession } from "@/lib/session";
import { isMockMode, mockServerState } from "@/lib/mock-server-state";

/** 仅 mock 模式：标记已初始化、记住新密码，并直接登录 */
export async function POST(request: NextRequest) {
  if (!isMockMode()) return NextResponse.json({ error: { code: "NOT_FOUND", message: "mock 未启用" } }, { status: 404 });
  const body = (await request.json().catch(() => ({}))) as { password?: string };
  const s = mockServerState();
  if (body.password) s.password = body.password;
  if (!s.password) {
    return NextResponse.json({ error: { code: "VALIDATION_FAILED", message: "首次初始化必须设置管理员密码" } }, { status: 400 });
  }
  s.initialized = true;
  const res = NextResponse.json({ ok: true });
  setMockSession(res, request);
  return res;
}
