import type { Metadata } from "next";
import { Suspense } from "react";
import { ConfigPage } from "@/components/settings/config-page";

export const metadata: Metadata = { title: "配置与备份" };

export default function ConfigRoute() {
  return (
    <Suspense>
      <ConfigPage />
    </Suspense>
  );
}
