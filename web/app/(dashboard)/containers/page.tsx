import type { Metadata } from "next";
import { Suspense } from "react";
import { ContainersPage } from "@/components/containers/containers-page";

export const metadata: Metadata = { title: "容器列表" };

export default function ContainersRoute() {
  return (
    <Suspense>
      <ContainersPage />
    </Suspense>
  );
}
