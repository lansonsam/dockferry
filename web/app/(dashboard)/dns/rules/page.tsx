import { redirect } from "next/navigation";

export default function DnsRulesRoute() {
  redirect("/dns/servers?tab=rules");
}
