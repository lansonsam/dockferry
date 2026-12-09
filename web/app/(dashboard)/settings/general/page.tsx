import type { Metadata } from "next";
import { GeneralSettingsPage } from "@/components/settings/general-page";

export const metadata: Metadata = { title: "常规设置" };

export default function GeneralSettingsRoute() {
  return (
    <GeneralSettingsPage />
  );
}
