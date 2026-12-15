import { redirect } from "next/navigation";

export default function NetworkRoute() {
  redirect("/containers?tab=network");
}
