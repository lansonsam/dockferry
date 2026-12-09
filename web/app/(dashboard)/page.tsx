import type { Metadata } from "next";
import { Dashboard } from "@/components/dashboard/dashboard";

export const metadata: Metadata = { title: "仪表盘" };

export default function DashboardPage() {
  return <Dashboard />;
}
