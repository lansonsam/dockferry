import { redirect } from "next/navigation";

export default function SecurityRoute() {
  redirect("/settings/general?tab=security");
}
