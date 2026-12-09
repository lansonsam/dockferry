import type { Metadata } from "next";
import { GroupsPage } from "@/components/proxies/groups-page";

export const metadata: Metadata = { title: "策略组" };

export default function GroupsRoute() {
  return (
    <GroupsPage />
  );
}
