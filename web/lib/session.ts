import type { NextRequest, NextResponse } from "next/server";

/** 会话 Cookie 名（需与 dockferry-core 保持一致） */
export const SESSION_COOKIE = "dockferry_session";

/** mock 模式下签发会话 Cookie（httpOnly; SameSite=Strict） */
export function setMockSession(res: NextResponse, request: NextRequest) {
  res.cookies.set(SESSION_COOKIE, `mock-${crypto.randomUUID()}`, {
    httpOnly: true,
    sameSite: "strict",
    secure: request.nextUrl.protocol === "https:",
    path: "/",
    maxAge: 60 * 60 * 24 * 7,
  });
}
