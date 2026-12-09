import { z } from "zod";
import { okSchema } from "@/schemas/common";
import {
  dnsCacheSchema,
  dnsConfigSchema,
  dnsFilterSchema,
  dnsRecordSchema,
  dnsRuleSchema,
  dnsServerSchema,
  dnsStatsSchema,
  type DnsConfig,
  type DnsFilterInput,
  type DnsRecordInput,
  type DnsRuleInput,
  type DnsServerInput,
} from "@/schemas/dns";
import { qs, request } from "./client";
import { crudResource } from "./resource";

export const dnsServersApi = {
  ...crudResource<typeof dnsServerSchema, DnsServerInput>("/dns/servers", dnsServerSchema),
  test: (id: string) => request(dnsServerSchema, "POST", `/dns/servers/${id}/test`),
};
export const dnsRulesApi = {
  ...crudResource<typeof dnsRuleSchema, DnsRuleInput>("/dns/rules", dnsRuleSchema),
  reorder: (ids: string[]) => request(okSchema, "PUT", "/dns/rules/order", { ids }),
};
export const dnsRecordsApi = {
  ...crudResource<typeof dnsRecordSchema, DnsRecordInput>("/dns/records", dnsRecordSchema),
  importHosts: (text: string) =>
    request(z.object({ added: z.number(), skipped: z.number() }), "POST", "/dns/records/import", { text }),
};
export const dnsFiltersApi = {
  ...crudResource<typeof dnsFilterSchema, DnsFilterInput>("/dns/filters", dnsFilterSchema),
  refresh: (id: string) => request(dnsFilterSchema, "POST", `/dns/filters/${id}/refresh`),
};
export const dnsApi = {
  config: () => request(dnsConfigSchema, "GET", "/dns/config"),
  updateConfig: (patch: Partial<DnsConfig>) => request(dnsConfigSchema, "PATCH", "/dns/config", patch),
  stats: () => request(dnsStatsSchema, "GET", "/dns/stats"),
  cache: (q?: string) => request(dnsCacheSchema, "GET", `/dns/cache${qs({ q })}`),
  clearCache: (domain?: string) => request(okSchema, "DELETE", `/dns/cache${qs({ domain })}`),
};
