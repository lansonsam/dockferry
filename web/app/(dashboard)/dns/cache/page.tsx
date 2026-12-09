import type { Metadata } from "next";
import { DnsCachePage } from "@/components/dns/cache-page";

export const metadata: Metadata = { title: "DNS 缓存" };

export default function DnsCacheRoute() {
  return (
    <DnsCachePage />
  );
}
