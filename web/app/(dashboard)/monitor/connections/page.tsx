import type { Metadata } from "next";
import { ConnectionsPage } from "@/components/monitor/connections-page";

export const metadata: Metadata = { title: "实时连接" };

export default function ConnectionsRoute() {
  return (
    <ConnectionsPage />
  );
}
