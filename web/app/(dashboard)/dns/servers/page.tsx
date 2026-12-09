import type { Metadata } from "next";
import { DnsServersPage } from "@/components/dns/servers-page";

export const metadata: Metadata = { title: "上游服务器" };

export default function DnsServersRoute() {
  return (
    <DnsServersPage />
  );
}
