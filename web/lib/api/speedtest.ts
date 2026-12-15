import { delayResultSchema } from "@/schemas/node";
import { dnsServerSchema } from "@/schemas/dns";
import { qs, request } from "./client";

export type ProbeKind = "nodes" | "groups" | "dns";

/** 每个任务只请求一个目标。策略组按当前出站计一次，DNS 使用上游自身地址。 */
export async function measureDelay(kind: ProbeKind, id: string, target: string, timeoutMs: number, signal: AbortSignal) {
  const key = encodeURIComponent(id);
  if (kind === "dns") {
    const server = await request(dnsServerSchema, "POST", `/dns/servers/${key}/test${qs({ timeoutMs })}`, undefined, signal);
    return server.latency;
  }
  const rows = kind === "groups"
    ? await request(delayResultSchema, "POST", `/groups/${key}/delay${qs({ mode: "outbound", target, timeoutMs })}`, undefined, signal)
    : await request(delayResultSchema, "POST", `/nodes/delay${qs({ target, timeoutMs })}`, { ids: [id] }, signal);
  if (rows.length !== 1 || rows[0].id !== id) throw new Error("测速结果与请求不匹配");
  return rows[0].skipped ? "skipped" : rows[0].latency;
}
