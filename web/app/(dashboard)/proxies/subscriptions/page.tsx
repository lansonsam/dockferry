import { redirect } from "next/navigation";

export default function SubscriptionsRoute() {
  redirect("/proxies/nodes?tab=subscriptions");
}
