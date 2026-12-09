import type { Metadata } from "next";
import { DnsRulesPage } from "@/components/dns/rules-page";

export const metadata: Metadata = { title: "DNS 分流规则" };

export default function DnsRulesRoute() {
  return (
    <DnsRulesPage />
  );
}
