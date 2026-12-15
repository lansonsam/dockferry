import { NextResponse, type NextRequest } from "next/server";
import { isMockMode, mockServerState, mockSetupStatus } from "@/lib/mock-server-state";

export function POST(request: NextRequest) {
  if (!isMockMode()) return NextResponse.json({ error: { code: "NOT_FOUND", message: "mock 未启用" } }, { status: 404 });
  const s = mockServerState();
  if (s.initialized) return NextResponse.json(mockSetupStatus(s));
  const active = s.lease && s.lease.expires > Date.now() ? s.lease : undefined;
  if (active && request.cookies.get("dockferry_setup")?.value !== active.token) {
    return NextResponse.json({ error: { code: "SETUP_IN_PROGRESS", message: "当前正在初始化，禁止访问" } }, { status: 423 });
  }
  if (s.password && !active) return NextResponse.json(mockSetupStatus(s));
  const res = NextResponse.json({ ...mockSetupStatus(s), setupAuthorized: !!s.password });
  const token = active?.token ?? crypto.randomUUID();
  s.lease = { token, expires: Date.now() + 900_000 };
  res.cookies.set("dockferry_setup", token, {
    httpOnly: true, sameSite: "strict", secure: request.nextUrl.protocol === "https:", path: "/api/mock/setup", maxAge: 900,
  });
  return res;
}
