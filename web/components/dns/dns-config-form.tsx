"use client";

import { useDraftMutation } from "@/hooks/use-api";
import { dnsApi } from "@/lib/api/dns";
import { qk } from "@/lib/query-keys";
import type { DnsConfig } from "@/schemas/dns";

/** 修改 DNS 全局设置（进入草稿） */
export function useDnsConfigMutation(success = "DNS 设置已保存为草稿") {
  return useDraftMutation((patch: Partial<DnsConfig>) => dnsApi.updateConfig(patch), {
    invalidate: [qk.dns.config()],
    success,
  });
}
