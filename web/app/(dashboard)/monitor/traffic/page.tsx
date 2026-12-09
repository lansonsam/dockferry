import type { Metadata } from "next";
import { TrafficPage } from "@/components/monitor/traffic-page";

export const metadata: Metadata = { title: "流量统计" };

export default function TrafficRoute() {
  return (
    <TrafficPage />
  );
}
