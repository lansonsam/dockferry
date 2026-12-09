import type { Metadata } from "next";
import { Suspense } from "react";
import { NodesPage } from "@/components/proxies/nodes-page";

export const metadata: Metadata = { title: "节点" };

export default function NodesRoute() {
  return (
    <Suspense>
      <NodesPage />
    </Suspense>
  );
}
