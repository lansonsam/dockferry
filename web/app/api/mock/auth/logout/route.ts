import { NextResponse } from "next/server";
import { SESSION_COOKIE } from "@/lib/session";
import { isMockMode } from "@/lib/mock-server-state";

export async function POST() {
  if (!isMockMode()) return NextResponse.json({ error: { code: "NOT_FOUND", message: "mock 未启用" } }, { status: 404 });
  const res = NextResponse.json({ ok: true });
  res.cookies.delete(SESSION_COOKIE);
  return res;
}
