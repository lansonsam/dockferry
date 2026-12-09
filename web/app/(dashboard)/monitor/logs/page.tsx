import type { Metadata } from "next";
import { LogsPage } from "@/components/monitor/logs-page";

export const metadata: Metadata = { title: "日志" };

export default function LogsRoute() {
  return (
    <LogsPage />
  );
}
