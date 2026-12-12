import { NextResponse } from "next/server";
import { isMockMode, mockServerState, mockSetupStatus } from "@/lib/mock-server-state";

export const dynamic = "force-dynamic";

/** 仅 mock 模式：初始化状态（proxy.ts 与浏览器 mock 都会读取） */
export async function GET() {
  if (!isMockMode()) return NextResponse.json({ error: { code: "NOT_FOUND", message: "mock 未启用" } }, { status: 404 });
  const s = mockServerState();
  return NextResponse.json(mockSetupStatus(s));
}
