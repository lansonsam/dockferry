import type { Metadata } from "next";
import { CorePage } from "@/components/settings/core-page";

export const metadata: Metadata = { title: "内核管理" };

export default function CoreRoute() {
  return (
    <CorePage />
  );
}
