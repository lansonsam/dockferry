import type { Metadata } from "next";
import { Suspense } from "react";
import { DnsServersPage } from "@/components/dns/servers-page";

export const metadata: Metadata = { title: "DNS 设置" };

export default function DnsServersRoute() {
  return (
    <Suspense>
      <DnsServersPage />
    </Suspense>
  );
}
