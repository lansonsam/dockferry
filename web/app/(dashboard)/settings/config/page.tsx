import type { Metadata } from "next";
import { ConfigPage } from "@/components/settings/config-page";

export const metadata: Metadata = { title: "配置文件" };

export default function ConfigRoute() {
  return (
    <ConfigPage />
  );
}
