import type { Metadata } from "next";
import { DnsLogsPage } from "@/components/dns/logs-page";

export const metadata: Metadata = { title: "DNS 查询日志" };

export default function DnsLogsRoute() {
  return (
    <DnsLogsPage />
  );
}
