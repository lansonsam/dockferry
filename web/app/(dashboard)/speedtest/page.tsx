import { redirect } from "next/navigation";

export default function SpeedTestRedirectPage() {
  redirect("/proxies/nodes?tab=speedtest");
}
