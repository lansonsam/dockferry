import { redirect } from "next/navigation";

export default function CoreRoute() {
  redirect("/settings/general?tab=core");
}
