import type { Metadata } from "next";
import { SecurityPage } from "@/components/settings/security-page";

export const metadata: Metadata = { title: "安全" };

export default function SecurityRoute() {
  return (
    <SecurityPage />
  );
}
