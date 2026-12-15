import { redirect } from "next/navigation";

export default function Page() {
  redirect("/monitor/logs?tab=dns");
}
