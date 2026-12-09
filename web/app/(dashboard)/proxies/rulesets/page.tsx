import type { Metadata } from "next";
import { RulesetsPage } from "@/components/proxies/rulesets-page";

export const metadata: Metadata = { title: "规则集" };

export default function RulesetsRoute() {
  return (
    <RulesetsPage />
  );
}
