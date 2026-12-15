import { redirect } from "next/navigation";

export default function DnsCacheRoute() {
  redirect("/dns/servers?tab=cache");
}
