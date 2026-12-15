import { redirect } from "next/navigation";

export default function RulesetsRoute() {
  redirect("/proxies/rules?tab=rulesets");
}
