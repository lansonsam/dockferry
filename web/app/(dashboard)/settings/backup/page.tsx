import { redirect } from "next/navigation";

export default function BackupRoute() {
  redirect("/settings/config?tab=backup");
}
