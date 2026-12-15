import { redirect } from "next/navigation";

export default function DnsFiltersRoute() {
  redirect("/dns/records?tab=filters");
}
