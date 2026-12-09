import type { Metadata } from "next";
import { DnsRecordsPage } from "@/components/dns/records-page";

export const metadata: Metadata = { title: "本地记录" };

export default function DnsRecordsRoute() {
  return (
    <DnsRecordsPage />
  );
}
