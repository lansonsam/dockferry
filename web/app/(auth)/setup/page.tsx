import type { Metadata } from "next";
import { Suspense } from "react";
import { SetupWizard } from "@/components/setup/setup-wizard";

export const metadata: Metadata = { title: "初始化" };

export default function SetupPage() {
  return (
    <Suspense>
      <SetupWizard />
    </Suspense>
  );
}
