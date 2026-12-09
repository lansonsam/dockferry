import type { Metadata } from "next";
import { DnsFiltersPage } from "@/components/dns/filters-page";

export const metadata: Metadata = { title: "广告过滤" };

export default function DnsFiltersRoute() {
  return (
    <DnsFiltersPage />
  );
}
