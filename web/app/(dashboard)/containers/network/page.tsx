import type { Metadata } from "next";
import { NetworkPage } from "@/components/containers/network-page";

export const metadata: Metadata = { title: "代理网络" };

export default function NetworkRoute() {
  return (
    <NetworkPage />
  );
}
