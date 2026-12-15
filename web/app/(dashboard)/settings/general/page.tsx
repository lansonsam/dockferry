import type { Metadata } from "next";
import { Suspense } from "react";
import { GeneralSettingsPage } from "@/components/settings/general-page";

export const metadata: Metadata = { title: "系统设置" };

export default function GeneralSettingsRoute() {
  return (
    <Suspense>
      <GeneralSettingsPage />
    </Suspense>
  );
}
