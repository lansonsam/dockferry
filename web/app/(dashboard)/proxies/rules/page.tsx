import type { Metadata } from "next";
import { Suspense } from "react";
import { RulesPage } from "@/components/proxies/rules-page";

export const metadata: Metadata = { title: "路由规则" };

export default function RulesRoute() {
  return (
    <Suspense>
      <RulesPage />
    </Suspense>
  );
}
