import type { Metadata } from "next";
import { Suspense } from "react";
import { DnsRecordsPage } from "@/components/dns/records-page";

export const metadata: Metadata = { title: "记录与过滤" };

export default function DnsRecordsRoute() {
  return (
    <Suspense>
      <DnsRecordsPage />
    </Suspense>
  );
}
