import type { Metadata } from "next";
import { SubscriptionsPage } from "@/components/proxies/subscriptions-page";

export const metadata: Metadata = { title: "订阅" };

export default function SubscriptionsRoute() {
  return (
    <SubscriptionsPage />
  );
}
