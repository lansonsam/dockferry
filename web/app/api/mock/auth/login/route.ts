import { NextResponse, type NextRequest } from "next/server";
import { setMockSession } from "@/lib/session";
import { isMockMode, mockServerState } from "@/lib/mock-server-state";

/** 仅 mock 模式：校验初始化向导里设置的密码，签发 httpOnly 会话 Cookie */
export async function POST(request: NextRequest) {
  if (!isMockMode()) {
    return NextResponse.json({ error: { code: "NOT_FOUND", message: "mock 登录未启用" } }, { status: 404 });
  }
  const state = mockServerState();
  if (!state.initialized || !state.password) {
    return NextResponse.json({ error: { code: "NOT_INITIALIZED", message: "请先完成初始化向导" } }, { status: 409 });
  }
  const body = (await request.json().catch(() => ({}))) as { password?: string };
  if (body.password !== state.password) {
    return NextResponse.json({ error: { code: "INVALID_PASSWORD", message: "密码错误" } }, { status: 401 });
  }
  const res = NextResponse.json({ ok: true });
  setMockSession(res, request);
  return res;
}
